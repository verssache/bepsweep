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

type UserRepository struct {
	pool *pgxpool.Pool
}

func NewUserRepository(pool *pgxpool.Pool) *UserRepository {
	return &UserRepository{pool: pool}
}

func (r *UserRepository) Create(ctx context.Context, user *models.User) error {
	return r.pool.QueryRow(ctx, `
		INSERT INTO users (telegram_id, username, first_name, last_name, referral_code, referred_by, referral_reward_claimed, is_admin, balance_wei, wallet_index, created_at, updated_at, last_active_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::numeric, $10, $11, $12, $13)
		RETURNING id`,
		user.TelegramID, user.Username, user.FirstName, user.LastName, user.ReferralCode, user.ReferredBy,
		user.ReferralRewardClaimed, user.IsAdmin, money.ToDB(user.BalanceWei), user.WalletIndex,
		user.CreatedAt, user.UpdatedAt, user.LastActiveAt,
	).Scan(&user.ID)
}

func (r *UserRepository) GetByTelegramID(ctx context.Context, telegramID int64) (*models.User, error) {
	return r.scanUser(r.pool.QueryRow(ctx, userColumns+` WHERE telegram_id = $1`, telegramID))
}

func (r *UserRepository) GetByReferralCode(ctx context.Context, code string) (*models.User, error) {
	return r.scanUser(r.pool.QueryRow(ctx, userColumns+` WHERE referral_code = $1`, code))
}

func (r *UserRepository) ExistsByTelegramID(ctx context.Context, telegramID int64) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE telegram_id = $1)`, telegramID).Scan(&exists)
	return exists, err
}

func (r *UserRepository) UpdateLastActive(ctx context.Context, telegramID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET last_active_at = $1 WHERE telegram_id = $2`, time.Now(), telegramID)
	return err
}

func (r *UserRepository) MarkReferralRewardClaimed(ctx context.Context, telegramID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET referral_reward_claimed = TRUE, updated_at = $1 WHERE telegram_id = $2`, time.Now(), telegramID)
	return err
}

func (r *UserRepository) SetReferredBy(ctx context.Context, telegramID, referrerID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET referred_by = $1, updated_at = $2 WHERE telegram_id = $3`, referrerID, time.Now(), telegramID)
	return err
}

func (r *UserRepository) CountAll(ctx context.Context) (int64, error) {
	var count int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

func (r *UserRepository) CountByReferrer(ctx context.Context, referrerTelegramID int64) (int64, error) {
	var count int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE referred_by = $1`, referrerTelegramID).Scan(&count)
	return count, err
}

func (r *UserRepository) GetAll(ctx context.Context, skip, limit int64) ([]*models.User, error) {
	rows, err := r.pool.Query(ctx, userColumns+` ORDER BY created_at DESC OFFSET $1 LIMIT $2`, skip, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanUsers(rows)
}

func (r *UserRepository) GetAllTelegramIDs(ctx context.Context) ([]int64, error) {
	rows, err := r.pool.Query(ctx, `SELECT telegram_id FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SumBalancesWei is the cached-projection total, used to cross-check the ledger.
func (r *UserRepository) SumBalancesWei(ctx context.Context) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(balance_wei), 0)::text FROM users`))
}

func (r *UserRepository) scanUser(row pgx.Row) (*models.User, error) {
	var user models.User
	var balance string
	err := row.Scan(&user.ID, &user.TelegramID, &user.Username, &user.FirstName, &user.LastName,
		&user.ReferralCode, &user.ReferredBy, &user.ReferralRewardClaimed, &user.IsAdmin,
		&balance, &user.WalletIndex, &user.CreatedAt, &user.UpdatedAt, &user.LastActiveAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if user.BalanceWei, err = money.FromDB(balance); err != nil {
		return nil, err
	}
	return &user, nil
}

func scanUsers(rows pgx.Rows) ([]*models.User, error) {
	users := make([]*models.User, 0)
	for rows.Next() {
		var user models.User
		var balance string
		if err := rows.Scan(&user.ID, &user.TelegramID, &user.Username, &user.FirstName, &user.LastName,
			&user.ReferralCode, &user.ReferredBy, &user.ReferralRewardClaimed, &user.IsAdmin,
			&balance, &user.WalletIndex, &user.CreatedAt, &user.UpdatedAt, &user.LastActiveAt); err != nil {
			return nil, err
		}
		v, err := money.FromDB(balance)
		if err != nil {
			return nil, err
		}
		user.BalanceWei = v
		users = append(users, &user)
	}
	return users, rows.Err()
}

const userColumns = `SELECT id, telegram_id, username, first_name, last_name, referral_code, referred_by, referral_reward_claimed, is_admin, balance_wei::text, wallet_index, created_at, updated_at, last_active_at FROM users`
