package repositories

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InvoiceRepository owns payment intents and their payment addresses.
type InvoiceRepository struct {
	pool *pgxpool.Pool
}

func NewInvoiceRepository(pool *pgxpool.Pool) *InvoiceRepository {
	return &InvoiceRepository{pool: pool}
}

// CreateWithAddress stores an invoice and reserves its payment address as a
// wallet row in the same transaction, so the address is routable the moment
// the row commits and can never be double-allocated.
func (r *InvoiceRepository) CreateWithAddress(ctx context.Context, inv *models.Invoice, wallet *models.Wallet) (int64, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	// Normalize before insert so the address is routable by the ingest loop,
	// which compares lowercased addresses.
	wallet.Address = NormalizeAddress(wallet.Address)
	inv.PaymentAddress = wallet.Address

	if _, err := tx.Exec(ctx, `
		INSERT INTO wallets (telegram_id, address, address_type, derivation_path, derivation_index, salt, chain_id, factory_address, init_code_hash, derivation_version, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		wallet.TelegramID, wallet.Address, models.WalletSourceInvoice, wallet.DerivationPath, wallet.DerivationIndex,
		wallet.Salt, wallet.ChainID, wallet.FactoryAddress, wallet.InitCodeHash, wallet.DerivationVersion, wallet.CreatedAt); err != nil {
		return 0, err
	}

	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO invoices (external_id, telegram_id, description, amount_wei, received_wei, status, payment_address, salt, derivation_path, chain_id, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4::numeric, 0, $5, $6, $7, $8, $9, $10, $11, $11)
		RETURNING id`,
		inv.ExternalID, inv.TelegramID, inv.Description, money.ToDB(inv.AmountWei), models.InvoiceStatusPending,
		inv.PaymentAddress, inv.Salt, inv.DerivationPath, inv.ChainID, inv.ExpiresAt, inv.CreatedAt,
	).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

func (r *InvoiceRepository) GetByID(ctx context.Context, id int64) (*models.Invoice, error) {
	return scanInvoice(r.pool.QueryRow(ctx, invoiceSelect+` WHERE id = $1`, id))
}

func (r *InvoiceRepository) GetByExternalID(ctx context.Context, externalID string) (*models.Invoice, error) {
	return scanInvoice(r.pool.QueryRow(ctx, invoiceSelect+` WHERE external_id = $1`, externalID))
}

func (r *InvoiceRepository) GetByPaymentAddress(ctx context.Context, address string) (*models.Invoice, error) {
	return scanInvoice(r.pool.QueryRow(ctx, invoiceSelect+` WHERE payment_address = $1`, address))
}

// AddPayment credits received_wei and flips the invoice to paid once the amount
// is met. Guarded so only a pending invoice can transition, and only a single
// caller observes the paid transition. Returns the updated invoice and whether
// this call is the one that completed it.
func (r *InvoiceRepository) AddPayment(ctx context.Context, id int64, amountWei *big.Int, at time.Time) (*models.Invoice, bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)

	inv, err := scanInvoice(tx.QueryRow(ctx, invoiceSelect+` WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return nil, false, err
	}
	if inv == nil {
		return nil, false, pgx.ErrNoRows
	}

	newReceived := money.Add(inv.ReceivedWei, amountWei)
	newStatus := inv.Status
	justPaid := false
	if inv.Status == models.InvoiceStatusPending && newReceived.Cmp(inv.AmountWei) >= 0 {
		newStatus = models.InvoiceStatusPaid
		justPaid = true
	}

	if _, err := tx.Exec(ctx, `
		UPDATE invoices SET received_wei = $1::numeric, status = $2, paid_at = CASE WHEN $2 = 'paid' THEN $3 ELSE paid_at END, updated_at = $3
		WHERE id = $4`, money.ToDB(newReceived), newStatus, at, id); err != nil {
		return nil, false, err
	}

	inv.ReceivedWei = newReceived
	inv.Status = newStatus
	if justPaid {
		inv.PaidAt = &at
	}
	return inv, justPaid, tx.Commit(ctx)
}

// ExpireDue flips pending invoices past their expiry. Returns the ids expired.
func (r *InvoiceRepository) ExpireDue(ctx context.Context, now time.Time, limit int) ([]*models.Invoice, error) {
	rows, err := r.pool.Query(ctx, `
		UPDATE invoices SET status = 'expired', updated_at = $1
		WHERE id IN (
			SELECT id FROM invoices WHERE status = 'pending' AND expires_at <= $1 ORDER BY expires_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+invoiceColumns, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.Invoice, 0)
	for rows.Next() {
		inv, err := scanInvoice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (r *InvoiceRepository) ListByTelegramID(ctx context.Context, telegramID int64, limit int) ([]*models.Invoice, error) {
	rows, err := r.pool.Query(ctx, invoiceSelect+` WHERE telegram_id = $1 ORDER BY id DESC LIMIT $2`, telegramID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.Invoice, 0)
	for rows.Next() {
		inv, err := scanInvoice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (r *InvoiceRepository) CountByStatus(ctx context.Context, status models.InvoiceStatus) (int64, error) {
	var n int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM invoices WHERE status = $1`, status).Scan(&n)
	return n, err
}

const invoiceColumns = `id, external_id, telegram_id, description, amount_wei::text, received_wei::text, status, payment_address, salt, derivation_path, chain_id, expires_at, paid_at, created_at, updated_at`

const invoiceSelect = `SELECT ` + invoiceColumns + ` FROM invoices`

func scanInvoice(row pgx.Row) (*models.Invoice, error) {
	var inv models.Invoice
	var amount, received string
	err := row.Scan(&inv.ID, &inv.ExternalID, &inv.TelegramID, &inv.Description, &amount, &received,
		&inv.Status, &inv.PaymentAddress, &inv.Salt, &inv.DerivationPath, &inv.ChainID,
		&inv.ExpiresAt, &inv.PaidAt, &inv.CreatedAt, &inv.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if inv.AmountWei, err = money.FromDB(amount); err != nil {
		return nil, err
	}
	if inv.ReceivedWei, err = money.FromDB(received); err != nil {
		return nil, err
	}
	return &inv, nil
}
