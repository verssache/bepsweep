package repositories_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/verssache/bepsweep/internal/database"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/dbtest"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
)

// openDB returns a serialized, truncated database.
func openDB(t *testing.T) *database.Postgres {
	t.Helper()
	return dbtest.Open(t)
}

func insertUser(t *testing.T, db *database.Postgres, telegramID int64) {
	t.Helper()
	u := models.NewUser(telegramID, "user", "Test", "", "CODE"+time.Now().Format("150405.000000"), 0)
	if err := repositories.NewUserRepository(db.Pool()).Create(context.Background(), u); err != nil {
		t.Fatalf("create user: %v", err)
	}
}

func insertTransfer(t *testing.T, db *database.Postgres, txHash string, logIndex uint32) *models.ChainTransfer {
	t.Helper()
	repo := repositories.NewTransferRepository(db.Pool())
	tr := &models.ChainTransfer{
		ChainID:     56,
		BlockNumber: 1000,
		BlockHash:   "0xblock",
		TxHash:      txHash,
		LogIndex:    logIndex,
		Token:       "0x55d398326f99059ff775485246999027b3197955",
		FromAddress: "0x1111111111111111111111111111111111111111",
		ToAddress:   "0x2222222222222222222222222222222222222222",
		AmountWei:   money.MustParse("10"),
		Status:      models.TransferStatusDetected,
		DetectedAt:  time.Now(),
	}
	id, err := repo.Insert(context.Background(), tr)
	if err != nil || id == 0 {
		t.Fatalf("insert transfer: id=%d err=%v", id, err)
	}
	tr.ID = id
	return tr
}

func TestSettleDepositCreditsExactlyOnce(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	insertUser(t, db, 1)
	tr := insertTransfer(t, db, "0xaa", 0)

	deposits := repositories.NewDepositRepository(db.Pool())
	settlements := repositories.NewSettlementRepository(db.Pool())
	ledger := repositories.NewLedgerRepository(db.Pool())

	d := &models.Deposit{
		TelegramID: 1, TransferID: tr.ID, TxHash: tr.TxHash, LogIndex: tr.LogIndex,
		FromAddress: tr.FromAddress, ToAddress: tr.ToAddress, AmountWei: tr.AmountWei,
		Token: tr.Token, BlockNumber: tr.BlockNumber, BlockHash: tr.BlockHash,
		Status: models.TransferStatusDetected, CreatedAt: time.Now(),
	}
	id, err := deposits.Create(ctx, d)
	if err != nil || id == 0 {
		t.Fatalf("create deposit: id=%d err=%v", id, err)
	}
	d.ID = id

	for attempt := range 3 {
		res, err := settlements.SettleDeposit(ctx, repositories.SettleInput{
			Deposit: d, AmountWei: d.AmountWei, CreditToBalance: true, Now: time.Now(),
		})
		if err != nil {
			t.Fatalf("settle attempt %d: %v", attempt, err)
		}
		if attempt == 0 && !res.Credited {
			t.Fatalf("first settle did not credit")
		}
		if attempt > 0 && res.Credited {
			t.Fatalf("attempt %d credited twice", attempt)
		}
	}

	balances := repositories.NewUserRepository(db.Pool())
	user, err := balances.GetByTelegramID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !money.Equal(user.BalanceWei, money.MustParse("10")) {
		t.Fatalf("balance = %s, want 10", money.ToDB(user.BalanceWei))
	}

	liability, err := ledger.TotalLiabilityWei(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !money.Equal(liability, money.MustParse("10")) {
		t.Fatalf("liability = %s, want 10", money.ToDB(liability))
	}
	balanced, err := ledger.JournalBalanced(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !balanced {
		t.Fatal("journal did not balance to zero")
	}
}

func TestInvoicePaymentDoesNotCreditBalance(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	insertUser(t, db, 7)

	invoices := repositories.NewInvoiceRepository(db.Pool())
	settlements := repositories.NewSettlementRepository(db.Pool())
	ledger := repositories.NewLedgerRepository(db.Pool())

	wallet := models.NewCreate2Wallet(models.Create2WalletInput{
		TelegramID: 7, Address: "0x3333333333333333333333333333333333333333",
		Salt: "0xsalt", ChainID: 56, FactoryAddress: "0xfactory", InitCodeHash: "0xhash",
		DerivationVersion: "v1", DerivationIndex: 1, AllocationID: "invoice:1",
		Source: models.WalletSourceInvoice,
	})
	inv := &models.Invoice{
		TelegramID: 7, Description: "order", AmountWei: money.MustParse("5"),
		Status: models.InvoiceStatusPending, PaymentAddress: wallet.Address,
		ChainID: 56, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	invID, err := invoices.CreateWithAddress(ctx, inv, wallet)
	if err != nil {
		t.Fatalf("create invoice: %v", err)
	}

	tr := insertTransfer(t, db, "0xbb", 1)
	deposits := repositories.NewDepositRepository(db.Pool())
	d := &models.Deposit{
		TelegramID: 7, TransferID: tr.ID, InvoiceID: invID, TxHash: tr.TxHash, LogIndex: tr.LogIndex,
		FromAddress: tr.FromAddress, ToAddress: tr.ToAddress, AmountWei: money.MustParse("5"),
		Token: tr.Token, BlockNumber: tr.BlockNumber, BlockHash: tr.BlockHash,
		Status: models.TransferStatusDetected, CreatedAt: time.Now(),
	}
	id, err := deposits.Create(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	d.ID = id

	res, err := settlements.SettleDeposit(ctx, repositories.SettleInput{
		Deposit: d, AmountWei: d.AmountWei, CreditToBalance: false, Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Credited || !res.InvoicePaid {
		t.Fatalf("settle = %+v, want credited+paid", res)
	}

	paid, err := invoices.GetByID(ctx, invID)
	if err != nil {
		t.Fatal(err)
	}
	if paid.Status != models.InvoiceStatusPaid {
		t.Fatalf("invoice status = %s, want paid", paid.Status)
	}

	// Invoice payment is revenue, so user liability must stay zero.
	liability, err := ledger.TotalLiabilityWei(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if liability.Sign() != 0 {
		t.Fatalf("liability = %s, want 0 for invoice payment", money.ToDB(liability))
	}
	revenue, err := ledger.AccountTotal(ctx, models.AccountRevenue)
	if err != nil {
		t.Fatal(err)
	}
	if !money.Equal(revenue, money.MustParse("5")) {
		t.Fatalf("revenue = %s, want 5", money.ToDB(revenue))
	}

	// A duplicate delivery of the same transfer must not double-count.
	if _, err := deposits.Create(ctx, d); err != nil {
		t.Fatalf("duplicate deposit insert should be a no-op, got %v", err)
	}
	again, err := settlements.SettleDeposit(ctx, repositories.SettleInput{
		Deposit: d, AmountWei: d.AmountWei, CreditToBalance: false, Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.Credited {
		t.Fatal("second settle credited")
	}
	paid2, _ := invoices.GetByID(ctx, invID)
	if !money.Equal(paid2.ReceivedWei, money.MustParse("5")) {
		t.Fatalf("received = %s, want 5", money.ToDB(paid2.ReceivedWei))
	}
}

func TestReferralVestsInSettlementTransaction(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	insertUser(t, db, 100) // referrer
	insertUser(t, db, 200) // referee

	referrals := repositories.NewReferralRepository(db.Pool())
	ref := models.NewReferral(100, 200, money.MustParse("1"))
	if err := referrals.Create(ctx, ref); err != nil {
		t.Fatal(err)
	}

	tr := insertTransfer(t, db, "0xcc", 0)
	deposits := repositories.NewDepositRepository(db.Pool())
	d := &models.Deposit{
		TelegramID: 200, TransferID: tr.ID, TxHash: tr.TxHash, LogIndex: tr.LogIndex,
		FromAddress: tr.FromAddress, ToAddress: tr.ToAddress, AmountWei: money.MustParse("3"),
		Token: tr.Token, BlockNumber: tr.BlockNumber, BlockHash: tr.BlockHash,
		Status: models.TransferStatusDetected, CreatedAt: time.Now(),
	}
	id, err := deposits.Create(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	d.ID = id

	pending, err := referrals.GetUnpaidByReferee(ctx, 200)
	if err != nil || pending == nil {
		t.Fatalf("expected unpaid referral, got %v %v", pending, err)
	}

	settlements := repositories.NewSettlementRepository(db.Pool())
	res, err := settlements.SettleDeposit(ctx, repositories.SettleInput{
		Deposit: d, AmountWei: d.AmountWei, CreditToBalance: true, Referral: pending, Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.ReferralCredited {
		t.Fatal("referral was not credited")
	}

	users := repositories.NewUserRepository(db.Pool())
	referrer, _ := users.GetByTelegramID(ctx, 100)
	if !money.Equal(referrer.BalanceWei, money.MustParse("1")) {
		t.Fatalf("referrer balance = %s, want 1", money.ToDB(referrer.BalanceWei))
	}
	referee, _ := users.GetByTelegramID(ctx, 200)
	if !money.Equal(referee.BalanceWei, money.MustParse("3")) {
		t.Fatalf("referee balance = %s, want 3", money.ToDB(referee.BalanceWei))
	}

	after, err := referrals.GetUnpaidByReferee(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	if after != nil {
		t.Fatal("referral still unpaid after settlement")
	}

	ledger := repositories.NewLedgerRepository(db.Pool())
	balanced, _ := ledger.JournalBalanced(ctx)
	if !balanced {
		t.Fatal("journal unbalanced after referral vesting")
	}
}

func TestDebitUserRejectsOverdrawAndIsIdempotent(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	insertUser(t, db, 5)
	ledger := repositories.NewLedgerRepository(db.Pool())

	if _, err := ledger.Entry(ctx, models.EntryKindDeposit, "deposit", "seed", "seed-1", "",
		repositories.Posting{Account: models.AccountUserLiability, TelegramID: 5, DeltaWei: money.MustParse("2")},
		repositories.Posting{Account: models.AccountExternal, DeltaWei: new(big.Int).Neg(money.MustParse("2"))},
	); err != nil {
		t.Fatal(err)
	}

	if _, err := ledger.DebitUser(ctx, 5, money.MustParse("3"), models.EntryKindServiceDebit, "svc", "x", "spend-1", ""); err != repositories.ErrInsufficientBalance {
		t.Fatalf("overdraw error = %v, want ErrInsufficientBalance", err)
	}

	ok, err := ledger.DebitUser(ctx, 5, money.MustParse("2"), models.EntryKindServiceDebit, "svc", "y", "spend-2", "")
	if err != nil || !ok {
		t.Fatalf("debit: ok=%v err=%v", ok, err)
	}
	ok, err = ledger.DebitUser(ctx, 5, money.MustParse("2"), models.EntryKindServiceDebit, "svc", "y", "spend-2", "")
	if err != nil || ok {
		t.Fatalf("replayed debit: ok=%v err=%v", ok, err)
	}

	bal, err := ledger.Balance(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Sign() != 0 {
		t.Fatalf("balance = %s, want 0", money.ToDB(bal))
	}
}
