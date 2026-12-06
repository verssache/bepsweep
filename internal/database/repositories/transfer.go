package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrUserNotFound        = errors.New("user not found")
	ErrInsufficientBalance = errors.New("insufficient balance")
)

// TransferRepository stores raw observed transfers. UNIQUE(chain_id, tx_hash,
// log_index) makes ingest idempotent, so a batch can be replayed after a crash.
type TransferRepository struct {
	pool *pgxpool.Pool
}

func NewTransferRepository(pool *pgxpool.Pool) *TransferRepository {
	return &TransferRepository{pool: pool}
}

func (r *TransferRepository) Insert(ctx context.Context, t *models.ChainTransfer) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO chain_transfers (chain_id, block_number, block_hash, tx_hash, log_index, tx_index, token, from_address, to_address, amount_wei, status, detected_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::numeric, $11, $12)
		ON CONFLICT (chain_id, tx_hash, log_index) DO NOTHING
		RETURNING id`,
		t.ChainID, t.BlockNumber, t.BlockHash, t.TxHash, t.LogIndex, t.TxIndex, t.Token,
		t.FromAddress, t.ToAddress, money.ToDB(t.AmountWei), t.Status, t.DetectedAt,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (r *TransferRepository) GetByID(ctx context.Context, id int64) (*models.ChainTransfer, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT id, chain_id, block_number, block_hash, tx_hash, log_index, tx_index, token, from_address, to_address, amount_wei::text, status, detected_at
		FROM chain_transfers WHERE id = $1`, id)
	return scanTransfer(row)
}

func (r *TransferRepository) ListByTo(ctx context.Context, to string, limit int) ([]*models.ChainTransfer, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, chain_id, block_number, block_hash, tx_hash, log_index, tx_index, token, from_address, to_address, amount_wei::text, status, detected_at
		FROM chain_transfers WHERE to_address = $1 ORDER BY block_number DESC, log_index DESC LIMIT $2`, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.ChainTransfer, 0)
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MarkDropped flags transfers whose block was reorged away.
func (r *TransferRepository) MarkDropped(ctx context.Context, blockNumber uint64, exceptHash string) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE chain_transfers SET status = $1
		WHERE block_number = $2 AND block_hash <> $3 AND status = $4`,
		models.TransferStatusDropped, blockNumber, exceptHash, models.TransferStatusDetected)
	return tag.RowsAffected(), err
}

func (r *TransferRepository) MarkCredited(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE chain_transfers SET status = $1 WHERE id = $2`, models.TransferStatusCredited, id)
	return err
}

// Cursor is the durable ingest position for a chain.
type Cursor struct {
	LastBlock uint64
	LastHash  string
}

type CursorRepository struct {
	pool *pgxpool.Pool
}

func NewCursorRepository(pool *pgxpool.Pool) *CursorRepository {
	return &CursorRepository{pool: pool}
}

func (r *CursorRepository) Get(ctx context.Context, chainID int64) (Cursor, error) {
	var c Cursor
	var block uint64
	err := r.pool.QueryRow(ctx, `SELECT last_processed_block, last_processed_hash FROM block_cursor WHERE chain_id = $1`, chainID).
		Scan(&block, &c.LastHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cursor{}, nil
	}
	c.LastBlock = block
	return c, err
}

// Advance moves the cursor forward. It refuses to move backwards, which keeps
// a replay of an older batch from silently un-committing newer state.
func (r *CursorRepository) Advance(ctx context.Context, chainID int64, block uint64, hash string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO block_cursor (chain_id, last_processed_block, last_processed_hash, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (chain_id) DO UPDATE
		SET last_processed_block = GREATEST(block_cursor.last_processed_block, EXCLUDED.last_processed_block),
		    last_processed_hash = CASE WHEN EXCLUDED.last_processed_block >= block_cursor.last_processed_block
		                              THEN EXCLUDED.last_processed_hash ELSE block_cursor.last_processed_hash END,
		    updated_at = now()`, chainID, block, hash)
	return err
}

// Rewind moves the cursor back to a reorged fork point.
func (r *CursorRepository) Rewind(ctx context.Context, chainID int64, block uint64, hash string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO block_cursor (chain_id, last_processed_block, last_processed_hash, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (chain_id) DO UPDATE
		SET last_processed_block = EXCLUDED.last_processed_block,
		    last_processed_hash = EXCLUDED.last_processed_hash,
		    updated_at = now()`, chainID, block, hash)
	return err
}

// DepositRepository stores user-facing deposit rows and their confirmation state.
type DepositRepository struct {
	pool *pgxpool.Pool
}

func NewDepositRepository(pool *pgxpool.Pool) *DepositRepository {
	return &DepositRepository{pool: pool}
}

func (r *DepositRepository) Create(ctx context.Context, d *models.Deposit) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO deposits (telegram_id, transfer_id, invoice_id, tx_hash, log_index, from_address, to_address, amount_wei, token, block_number, block_hash, status, message_id, confirmed_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::numeric, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (tx_hash, log_index) DO NOTHING
		RETURNING id`,
		d.TelegramID, d.TransferID, d.InvoiceID, d.TxHash, d.LogIndex, d.FromAddress, d.ToAddress,
		money.ToDB(d.AmountWei), d.Token, d.BlockNumber, d.BlockHash, d.Status, d.MessageID, d.ConfirmedAt, d.CreatedAt,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (r *DepositRepository) GetByTx(ctx context.Context, txHash string, logIndex uint32) (*models.Deposit, error) {
	return scanDeposit(r.pool.QueryRow(ctx, depositSelect+` WHERE tx_hash = $1 AND log_index = $2`, txHash, logIndex))
}

func (r *DepositRepository) GetByID(ctx context.Context, id int64) (*models.Deposit, error) {
	return scanDeposit(r.pool.QueryRow(ctx, depositSelect+` WHERE id = $1`, id))
}

func (r *DepositRepository) GetPending(ctx context.Context, limit int) ([]*models.Deposit, error) {
	rows, err := r.pool.Query(ctx, depositSelect+` WHERE status = $1 ORDER BY block_number, log_index LIMIT $2`, models.TransferStatusDetected, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.Deposit, 0)
	for rows.Next() {
		d, err := scanDeposit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *DepositRepository) SetMessageID(ctx context.Context, id int64, messageID int) error {
	_, err := r.pool.Exec(ctx, `UPDATE deposits SET message_id = $1 WHERE id = $2`, messageID, id)
	return err
}

// Settle marks a deposit credited. It is guarded by status so concurrent
// confirmers cannot both settle the same row.
func (r *DepositRepository) Settle(ctx context.Context, id int64, at time.Time) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE deposits SET status = $1, confirmed_at = $2
		WHERE id = $3 AND status = $4`, models.TransferStatusCredited, at, id, models.TransferStatusDetected)
	return tag.RowsAffected() > 0, err
}

func (r *DepositRepository) MarkDropped(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE deposits SET status = $1 WHERE id = $2`, models.TransferStatusDropped, id)
	return err
}

func (r *DepositRepository) ListByTelegramID(ctx context.Context, telegramID int64, limit int) ([]*models.Deposit, error) {
	rows, err := r.pool.Query(ctx, depositSelect+` WHERE telegram_id = $1 ORDER BY created_at DESC LIMIT $2`, telegramID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.Deposit, 0)
	for rows.Next() {
		d, err := scanDeposit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *DepositRepository) CountPending(ctx context.Context) (int64, error) {
	var n int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM deposits WHERE status = $1`, models.TransferStatusDetected).Scan(&n)
	return n, err
}

const depositSelect = `SELECT id, telegram_id, transfer_id, invoice_id, tx_hash, log_index, from_address, to_address, amount_wei::text, token, block_number, block_hash, status, message_id, confirmed_at, created_at FROM deposits`

func scanDeposit(row pgx.Row) (*models.Deposit, error) {
	var d models.Deposit
	var amount string
	err := row.Scan(&d.ID, &d.TelegramID, &d.TransferID, &d.InvoiceID, &d.TxHash, &d.LogIndex,
		&d.FromAddress, &d.ToAddress, &amount, &d.Token, &d.BlockNumber, &d.BlockHash,
		&d.Status, &d.MessageID, &d.ConfirmedAt, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := money.FromDB(amount)
	if err != nil {
		return nil, err
	}
	d.AmountWei = v
	return &d, nil
}

func scanTransfer(row pgx.Row) (*models.ChainTransfer, error) {
	var t models.ChainTransfer
	var amount string
	err := row.Scan(&t.ID, &t.ChainID, &t.BlockNumber, &t.BlockHash, &t.TxHash, &t.LogIndex,
		&t.TxIndex, &t.Token, &t.FromAddress, &t.ToAddress, &amount, &t.Status, &t.DetectedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := money.FromDB(amount)
	if err != nil {
		return nil, err
	}
	t.AmountWei = v
	return &t, nil
}
