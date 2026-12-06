package repositories

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SettleInput is everything needed to finalize one confirmed deposit.
type SettleInput struct {
	Deposit   *models.Deposit
	AmountWei *big.Int
	// CreditToBalance is true for personal deposits (liability) and false for
	// invoice payments (revenue, because the paid service is the deliverable).
	CreditToBalance bool
	// Referral, when set, vests the referrer reward in the same transaction.
	Referral *models.Referral
	Now      time.Time
}

// SettleResult reports which side effects this call actually performed.
type SettleResult struct {
	Credited         bool
	InvoicePaid      bool
	ReferralCredited bool
	SkippedReason    string
}

// SettlementRepository finalizes deposits. Everything that can double-credit
// lives in a single database transaction guarded by the deposit row lock and
// by per-journal idempotency keys.
type SettlementRepository struct {
	pool *pgxpool.Pool
}

func NewSettlementRepository(pool *pgxpool.Pool) *SettlementRepository {
	return &SettlementRepository{pool: pool}
}

func postingKey(journal, account string, telegramID int64) string {
	return fmt.Sprintf("%s|%s|%d", journal, account, telegramID)
}

// SettleDeposit credits a deposit exactly once.
func (r *SettlementRepository) SettleDeposit(ctx context.Context, in SettleInput) (SettleResult, error) {
	var res SettleResult
	d := in.Deposit
	if d == nil {
		return res, errors.New("deposit is required")
	}
	amount := in.AmountWei
	if amount == nil || amount.Sign() <= 0 {
		return res, errors.New("settlement amount must be positive")
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	var status models.TransferStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM deposits WHERE id = $1 FOR UPDATE`, d.ID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			res.SkippedReason = "deposit not found"
			return res, nil
		}
		return res, err
	}
	if status != models.TransferStatusDetected {
		res.SkippedReason = "already settled"
		return res, nil
	}

	journal := fmt.Sprintf("deposit:%s:%d", d.TxHash, d.LogIndex)
	amountStr := money.ToDB(amount)
	negative := new(big.Int).Neg(amount)

	if in.CreditToBalance {
		if err := insertPostings(ctx, tx, models.EntryKindDeposit, "deposit", journal,
			fmt.Sprintf("deposit %s", d.TxHash),
			[]Posting{
				{Account: models.AccountUserLiability, TelegramID: d.TelegramID, DeltaWei: amount},
				{Account: models.AccountExternal, DeltaWei: negative},
			}); err != nil {
			return res, err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET balance_wei = balance_wei + $1::numeric, updated_at = $2 WHERE telegram_id = $3`, amountStr, now, d.TelegramID); err != nil {
			return res, err
		}
	} else {
		if err := insertPostings(ctx, tx, models.EntryKindInvoicePayment, "invoice", journal,
			fmt.Sprintf("invoice payment %s", d.TxHash),
			[]Posting{
				{Account: models.AccountRevenue, DeltaWei: amount},
				{Account: models.AccountExternal, DeltaWei: negative},
			}); err != nil {
			return res, err
		}
	}

	if d.InvoiceID > 0 {
		var amountDue, received string
		var invoiceStatus models.InvoiceStatus
		if err := tx.QueryRow(ctx, `SELECT amount_wei::text, received_wei::text, status FROM invoices WHERE id = $1 FOR UPDATE`, d.InvoiceID).
			Scan(&amountDue, &received, &invoiceStatus); err != nil {
			return res, fmt.Errorf("load invoice %d: %w", d.InvoiceID, err)
		}
		due, err := money.FromDB(amountDue)
		if err != nil {
			return res, err
		}
		got, err := money.FromDB(received)
		if err != nil {
			return res, err
		}
		newReceived := money.Add(got, amount)
		newStatus := invoiceStatus
		if invoiceStatus == models.InvoiceStatusPending && newReceived.Cmp(due) >= 0 {
			newStatus = models.InvoiceStatusPaid
			res.InvoicePaid = true
		}
		if _, err := tx.Exec(ctx, `
			UPDATE invoices SET received_wei = $1::numeric, status = $2,
			       paid_at = CASE WHEN $2 = 'paid' AND paid_at IS NULL THEN $3 ELSE paid_at END,
			       updated_at = $3
			WHERE id = $4`, money.ToDB(newReceived), newStatus, now, d.InvoiceID); err != nil {
			return res, err
		}
		if res.InvoicePaid {
			payload := invoiceEventPayload{
				Event:       models.WebhookEventInvoicePaid,
				InvoiceID:   d.InvoiceID,
				Status:      string(newStatus),
				AmountWei:   money.ToDB(due),
				ReceivedWei: money.ToDB(newReceived),
				PaidAt:      now.UTC().Format(time.RFC3339),
			}
			if err := enqueueWebhook(ctx, tx, payload); err != nil {
				return res, err
			}
		}
	}

	if in.Referral != nil {
		rewardStr := money.ToDB(in.Referral.RewardWei)
		rewardJournal := fmt.Sprintf("referral:%d", in.Referral.RefereeTelegramID)
		tag, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (account, telegram_id, delta_wei, kind, ref_type, ref_id, idempotency_key, memo, created_at)
			VALUES ($1, $2, $3::numeric, $4, 'referral', $5, $6, '', $7),
			       ($8, 0, $9::numeric, $4, 'referral', $5, $10, '', $7)
			ON CONFLICT (idempotency_key) DO NOTHING`,
			models.AccountUserLiability, in.Referral.ReferrerTelegramID, rewardStr, models.EntryKindReferralReward,
			fmt.Sprintf("%d", in.Referral.RefereeTelegramID),
			postingKey(rewardJournal, models.AccountUserLiability, in.Referral.ReferrerTelegramID),
			now,
			models.AccountReferral, money.ToDB(new(big.Int).Neg(in.Referral.RewardWei)),
			postingKey(rewardJournal, models.AccountReferral, 0))
		if err != nil {
			return res, err
		}
		if tag.RowsAffected() > 0 {
			res.ReferralCredited = true
			if _, err := tx.Exec(ctx, `UPDATE users SET balance_wei = balance_wei + $1::numeric, updated_at = $2 WHERE telegram_id = $3`, rewardStr, now, in.Referral.ReferrerTelegramID); err != nil {
				return res, err
			}
			if _, err := tx.Exec(ctx, `UPDATE referrals SET reward_paid = TRUE, reward_paid_at = $1 WHERE referee_telegram_id = $2 AND reward_paid = FALSE`, now, in.Referral.RefereeTelegramID); err != nil {
				return res, err
			}
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE deposits SET status = $1, confirmed_at = $2 WHERE id = $3`, models.TransferStatusCredited, now, d.ID); err != nil {
		return res, err
	}
	if _, err := tx.Exec(ctx, `UPDATE chain_transfers SET status = $1 WHERE id = $2`, models.TransferStatusCredited, d.TransferID); err != nil {
		return res, err
	}

	depositEvent := invoiceEventPayload{
		Event:       models.WebhookEventDeposit,
		DepositID:   d.ID,
		TelegramID:  d.TelegramID,
		InvoiceID:   d.InvoiceID,
		TxHash:      d.TxHash,
		AmountWei:   money.ToDB(amount),
		FromAddress: d.FromAddress,
		ToAddress:   d.ToAddress,
	}
	if err := enqueueWebhook(ctx, tx, depositEvent); err != nil {
		return res, err
	}

	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	res.Credited = true
	return res, nil
}

// insertPostings writes a balanced journal inside an existing transaction.
func insertPostings(ctx context.Context, tx pgx.Tx, kind, refType, journal, memo string, postings []Posting) error {
	for _, p := range postings {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (account, telegram_id, delta_wei, kind, ref_type, ref_id, idempotency_key, memo, created_at)
			VALUES ($1, $2, $3::numeric, $4, $5, $6, $7, $8, now())
			ON CONFLICT (idempotency_key) DO NOTHING`,
			p.Account, p.TelegramID, money.ToDB(p.DeltaWei), kind, refType, journal,
			postingKey(journal, p.Account, p.TelegramID), memo); err != nil {
			return err
		}
	}
	return nil
}

// invoiceEventPayload is the shape sent to merchant webhooks.
type invoiceEventPayload struct {
	Event       string `json:"event"`
	DepositID   int64  `json:"deposit_id,omitempty"`
	InvoiceID   int64  `json:"invoice_id,omitempty"`
	TelegramID  int64  `json:"telegram_id,omitempty"`
	Status      string `json:"status,omitempty"`
	AmountWei   string `json:"amount_wei,omitempty"`
	ReceivedWei string `json:"received_wei,omitempty"`
	TxHash      string `json:"tx_hash,omitempty"`
	FromAddress string `json:"from_address,omitempty"`
	ToAddress   string `json:"to_address,omitempty"`
	PaidAt      string `json:"paid_at,omitempty"`
}

// enqueueWebhook fans a JSON payload out to every active endpoint.
func enqueueWebhook(ctx context.Context, tx pgx.Tx, payload invoiceEventPayload) error {
	body, err := marshalJSON(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO webhook_deliveries (endpoint_id, event_type, payload, next_attempt_at, created_at)
		SELECT id, $1, $2::jsonb, now(), now() FROM webhook_endpoints WHERE active = TRUE`,
		payload.Event, string(body))
	return err
}

// TotalCreditedDepositsWei sums every settled deposit.
func (r *SettlementRepository) TotalCreditedDepositsWei(ctx context.Context) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount_wei), 0)::text FROM deposits WHERE status = $1`, models.TransferStatusCredited))
}

// CountCreditedDeposits counts settled deposits.
func (r *SettlementRepository) CountCreditedDeposits(ctx context.Context) (int64, error) {
	var n int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM deposits WHERE status = $1`, models.TransferStatusCredited).Scan(&n)
	return n, err
}
