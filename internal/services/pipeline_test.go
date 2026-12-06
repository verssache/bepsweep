package services_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/dbtest"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"
	"github.com/verssache/bepsweep/internal/services"

	"go.uber.org/zap"
)

type recordingNotifier struct {
	detected  []*models.Deposit
	confirmed []*models.Deposit
	balances  []*moneyLine
	alerts    []string
}

func (n *recordingNotifier) DepositDetected(_ context.Context, d *models.Deposit, _ *models.Invoice, _ *big.Int) (int, error) {
	n.detected = append(n.detected, d)
	return 1, nil
}

func (n *recordingNotifier) DepositConfirmed(_ context.Context, d *models.Deposit, _ *models.Invoice, balance *big.Int) error {
	n.confirmed = append(n.confirmed, d)
	n.balances = append(n.balances, &moneyLine{v: balance})
	return nil
}

func (n *recordingNotifier) InvoicePaid(context.Context, *models.Invoice) error { return nil }
func (n *recordingNotifier) Alert(_ context.Context, text string) error {
	n.alerts = append(n.alerts, text)
	return nil
}

type moneyLine struct{ v *big.Int }

func openPipeline(t *testing.T) (*database.Postgres, *services.PaymentService, *recordingNotifier, *config.Config) {
	t.Helper()
	db := dbtest.Open(t)

	cfg := &config.Config{}
	cfg.BSC.ChainID = 56
	cfg.BSC.Confirmations = 3
	cfg.BSC.USDTContract = "0x55d398326f99059ff775485246999027b3197955"
	cfg.BSC.MinDepositWei = money.MustParse("0.01")
	cfg.Referral.RewardWei = money.MustParse("1")
	cfg.Referral.VestMinDepositWei = money.MustParse("1")

	payments := services.NewPaymentService(
		repositories.NewTransferRepository(db.Pool()),
		repositories.NewDepositRepository(db.Pool()),
		repositories.NewSettlementRepository(db.Pool()),
		repositories.NewWalletRepository(db.Pool()),
		repositories.NewInvoiceRepository(db.Pool()),
		repositories.NewLedgerRepository(db.Pool()),
		repositories.NewReferralRepository(db.Pool()),
		cfg,
		observability.NewMetrics(),
		zap.NewNop(),
	)
	notifier := &recordingNotifier{}
	payments.SetNotifier(notifier)
	return db, payments, notifier, cfg
}

// TestPipelineRoutesAndSettlesPersonalDeposit exercises the real ingest handler:
// insert transfer -> resolve wallet owner -> pending deposit -> confirmation.
func TestPipelineRoutesAndSettlesPersonalDeposit(t *testing.T) {
	db, payments, notifier, cfg := openPipeline(t)
	ctx := context.Background()

	users := repositories.NewUserRepository(db.Pool())
	u := models.NewUser(9001, "u", "U", "", "REF9001", 0)
	if err := users.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	wallets := repositories.NewWalletRepository(db.Pool())
	w := models.NewCreate2Wallet(models.Create2WalletInput{
		TelegramID: 9001, Address: "0xAbCd000000000000000000000000000000000001",
		Salt: "0xs", ChainID: 56, FactoryAddress: "0xf", InitCodeHash: "0xh",
		DerivationVersion: "create2-v1", DerivationIndex: 0, AllocationID: "user:9001",
	})
	if err := wallets.Create(ctx, w); err != nil {
		t.Fatal(err)
	}

	transfer := &models.ChainTransfer{
		ChainID: 56, BlockNumber: 500, BlockHash: "0xblock500",
		TxHash: "0xe2e", LogIndex: 0, Token: cfg.BSC.USDTContract,
		FromAddress: "0x1111111111111111111111111111111111111111",
		ToAddress:   "0xabcd000000000000000000000000000000000001",
		AmountWei:   money.MustParse("7.5"), Status: models.TransferStatusDetected, DetectedAt: time.Now(),
	}

	// Replay the same batch twice: ingest must be idempotent.
	for range 2 {
		if err := payments.IngestTransfers(ctx, []*models.ChainTransfer{transfer}); err != nil {
			t.Fatalf("ingest: %v", err)
		}
	}
	if len(notifier.detected) != 1 {
		t.Fatalf("detected notifications = %d, want 1", len(notifier.detected))
	}

	// Not enough confirmations: nothing credited.
	head := uint64(501)
	if err := payments.ConfirmDeposits(ctx, head, nil); err != nil {
		t.Fatal(err)
	}
	user, _ := users.GetByTelegramID(ctx, 9001)
	if user.BalanceWei.Sign() != 0 {
		t.Fatalf("credited too early: %s", money.ToDB(user.BalanceWei))
	}

	// Enough confirmations: credited exactly once.
	for range 2 {
		if err := payments.ConfirmDeposits(ctx, 502, nil); err != nil {
			t.Fatal(err)
		}
	}
	user, _ = users.GetByTelegramID(ctx, 9001)
	if !money.Equal(user.BalanceWei, money.MustParse("7.5")) {
		t.Fatalf("balance = %s, want 7.5", money.ToDB(user.BalanceWei))
	}
	if len(notifier.confirmed) != 1 {
		t.Fatalf("confirmed notifications = %d, want 1", len(notifier.confirmed))
	}
	if len(notifier.balances) != 1 || !money.Equal(notifier.balances[0].v, money.MustParse("7.5")) {
		t.Fatalf("notification balance mismatch: %+v", notifier.balances)
	}
}

func TestPipelineIgnoresUnknownAddressAndFilesOrphanMetric(t *testing.T) {
	db, payments, notifier, cfg := openPipeline(t)
	ctx := context.Background()

	transfer := &models.ChainTransfer{
		ChainID: 56, BlockNumber: 10, BlockHash: "0xb",
		TxHash: "0xorphan", LogIndex: 0, Token: cfg.BSC.USDTContract,
		FromAddress: "0x1111111111111111111111111111111111111111",
		ToAddress:   "0x9999999999999999999999999999999999999999",
		AmountWei:   money.MustParse("1"), Status: models.TransferStatusDetected, DetectedAt: time.Now(),
	}
	if err := payments.IngestTransfers(ctx, []*models.ChainTransfer{transfer}); err != nil {
		t.Fatal(err)
	}
	if len(notifier.detected) != 0 {
		t.Fatal("orphan transfer produced a notification")
	}
	var count int
	if err := db.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM deposits`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("deposits = %d, want 0", count)
	}
	// The raw transfer is still retained for forensics.
	if err := db.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM chain_transfers`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("chain_transfers = %d, want 1", count)
	}
}

func TestPipelineSettlesInvoiceAndExpires(t *testing.T) {
	db, payments, _, cfg := openPipeline(t)
	ctx := context.Background()

	users := repositories.NewUserRepository(db.Pool())
	u := models.NewUser(7001, "m", "M", "", "MERCH1", 0)
	if err := users.Create(ctx, u); err != nil {
		t.Fatal(err)
	}

	cfg.Create2.FactoryAddress = "0x1234567890abcdef1234567890abcdef12345678"
	cfg.Create2.InitCodeHash = "0x1111111111111111111111111111111111111111111111111111111111111111"
	cfg.Create2.DerivationVersion = "create2-v1"
	cfg.API.InvoiceTTL = time.Hour

	wallets := services.NewWalletService(
		repositories.NewWalletRepository(db.Pool()),
		repositories.NewSystemRepository(db.Pool()),
		services.NewCreate2AddressProvider(cfg.Create2, 56),
		zap.NewNop(),
	)
	invoiceSvc := services.NewInvoiceService(
		repositories.NewInvoiceRepository(db.Pool()),
		wallets,
		repositories.NewSettlementRepository(db.Pool()),
		users,
		repositories.NewLedgerRepository(db.Pool()),
		cfg, zap.NewNop(),
	)
	inv, err := invoiceSvc.CreateInvoice(ctx, services.CreateInvoiceInput{
		TelegramID: 7001, Amount: money.MustParse("4"),
	})
	if err != nil {
		t.Fatal(err)
	}

	transfer := &models.ChainTransfer{
		ChainID: 56, BlockNumber: 20, BlockHash: "0xinv",
		TxHash: "0xpay", LogIndex: 0, Token: cfg.BSC.USDTContract,
		FromAddress: "0x1111111111111111111111111111111111111111",
		ToAddress:   inv.PaymentAddress,
		AmountWei:   money.MustParse("4"), Status: models.TransferStatusDetected, DetectedAt: time.Now(),
	}
	if err := payments.IngestTransfers(ctx, []*models.ChainTransfer{transfer}); err != nil {
		t.Fatal(err)
	}
	if err := payments.ConfirmDeposits(ctx, 30, nil); err != nil {
		t.Fatal(err)
	}

	got, err := invoiceSvc.GetInvoice(ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.InvoiceStatusPaid {
		t.Fatalf("invoice status = %s, want paid", got.Status)
	}
	// Invoice payments are revenue, not user balance.
	u, _ = users.GetByTelegramID(ctx, 7001)
	if u.BalanceWei.Sign() != 0 {
		t.Fatalf("merchant user balance changed: %s", money.ToDB(u.BalanceWei))
	}

	// Expiry path.
	if _, err := db.Pool().Exec(ctx, `UPDATE invoices SET expires_at = now() - interval '1 minute' WHERE id <> $1 AND status = 'pending'`, inv.ID); err != nil {
		t.Fatal(err)
	}
	stale, err := invoiceSvc.CreateInvoice(ctx, services.CreateInvoiceInput{TelegramID: 7001, Amount: money.MustParse("1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE invoices SET expires_at = now() - interval '1 minute' WHERE id = $1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if err := payments.ExpireInvoices(ctx); err != nil {
		t.Fatal(err)
	}
	expired, err := invoiceSvc.GetInvoice(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if expired.Status != models.InvoiceStatusExpired {
		t.Fatalf("status = %s, want expired", expired.Status)
	}
}
