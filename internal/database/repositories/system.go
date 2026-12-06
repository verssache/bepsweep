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

type SystemRepository struct {
	pool *pgxpool.Pool
}

func NewSystemRepository(pool *pgxpool.Pool) *SystemRepository {
	return &SystemRepository{pool: pool}
}

// GetNextWalletIndex atomically hands out the next derivation index.
func (r *SystemRepository) GetNextWalletIndex(ctx context.Context) (uint32, error) {
	var next uint64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO system_state (id, next_derivation_index) VALUES ($1, 1)
		ON CONFLICT (id) DO UPDATE SET next_derivation_index = system_state.next_derivation_index + 1
		RETURNING next_derivation_index`, models.SystemStateWalletCounter,
	).Scan(&next)
	if err != nil {
		return 0, err
	}
	return uint32(next - 1), nil
}

func (r *SystemRepository) UpdateLastSweep(ctx context.Context, amountWei string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO system_state (id, last_sweep_at, total_swept_wei) VALUES ($1, $2, $3::numeric)
		ON CONFLICT (id) DO UPDATE SET last_sweep_at = EXCLUDED.last_sweep_at,
		    total_swept_wei = system_state.total_swept_wei + EXCLUDED.total_swept_wei`,
		models.SystemStateWalletCounter, time.Now(), amountWei)
	return err
}

func (r *SystemRepository) GetSweepStats(ctx context.Context) (lastSweep time.Time, totalSweptWei string, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT COALESCE(last_sweep_at, '0001-01-01'::timestamptz), total_swept_wei::text
		FROM system_state WHERE id = $1`, models.SystemStateWalletCounter).Scan(&lastSweep, &totalSweptWei)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, "0", nil
	}
	return lastSweep, totalSweptWei, err
}

func (r *SystemRepository) GetSweepScheduleEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := r.pool.QueryRow(ctx, `SELECT sweep_schedule_enabled FROM system_state WHERE id = $1`, models.SystemStateWalletCounter).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return enabled, err
}

func (r *SystemRepository) SetSweepScheduleEnabled(ctx context.Context, enabled bool) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO system_state (id, sweep_schedule_enabled) VALUES ($1, $2)
		ON CONFLICT (id) DO UPDATE SET sweep_schedule_enabled = EXCLUDED.sweep_schedule_enabled`, models.SystemStateWalletCounter, enabled)
	return err
}

// SweepRepository tracks CREATE2 deployAndSweep attempts.
type SweepRepository struct {
	pool *pgxpool.Pool
}

func NewSweepRepository(pool *pgxpool.Pool) *SweepRepository {
	return &SweepRepository{pool: pool}
}

func (r *SweepRepository) Create(ctx context.Context, s *models.Sweep) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO sweeps (telegram_id, wallet_id, wallet_address, collector, tx_hash, salt, amount_wei, status, attempts, last_error, block_number, confirmed_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7::numeric, $8, $9, $10, $11, $12, $13)
		RETURNING id`,
		s.TelegramID, s.WalletID, s.WalletAddress, s.Collector, s.TxHash, s.Salt,
		money.ToDB(s.AmountWei), s.Status, s.Attempts, s.LastError, s.BlockNumber, s.ConfirmedAt, s.CreatedAt,
	).Scan(&id)
	return id, err
}

func (r *SweepRepository) GetByTxHash(ctx context.Context, txHash string) (*models.Sweep, error) {
	return scanSweep(r.pool.QueryRow(ctx, sweepSelect+` WHERE tx_hash = $1`, txHash))
}

func (r *SweepRepository) ListPending(ctx context.Context, limit int) ([]*models.Sweep, error) {
	rows, err := r.pool.Query(ctx, sweepSelect+` WHERE status = $1 ORDER BY id LIMIT $2`, models.SweepStatusPending, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.Sweep, 0)
	for rows.Next() {
		s, err := scanSweep(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *SweepRepository) UpdateStatus(ctx context.Context, id int64, status models.SweepStatus, blockNumber uint64, errMsg string) error {
	var confirmedAt *time.Time
	if status == models.SweepStatusConfirmed {
		now := time.Now()
		confirmedAt = &now
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE sweeps SET status = $1, block_number = $2, last_error = $3, confirmed_at = COALESCE($4, confirmed_at)
		WHERE id = $5`, status, blockNumber, errMsg, confirmedAt, id)
	return err
}

const sweepSelect = `SELECT id, telegram_id, wallet_id, wallet_address, collector, tx_hash, salt, amount_wei::text, status, attempts, last_error, block_number, confirmed_at, created_at FROM sweeps`

func scanSweep(row pgx.Row) (*models.Sweep, error) {
	var s models.Sweep
	var amount string
	err := row.Scan(&s.ID, &s.TelegramID, &s.WalletID, &s.WalletAddress, &s.Collector, &s.TxHash, &s.Salt,
		&amount, &s.Status, &s.Attempts, &s.LastError, &s.BlockNumber, &s.ConfirmedAt, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.AmountWei, err = money.FromDB(amount); err != nil {
		return nil, err
	}
	return &s, nil
}
