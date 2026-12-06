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

type ReferralRepository struct {
	pool *pgxpool.Pool
}

func NewReferralRepository(pool *pgxpool.Pool) *ReferralRepository {
	return &ReferralRepository{pool: pool}
}

func (r *ReferralRepository) Create(ctx context.Context, referral *models.Referral) error {
	return r.pool.QueryRow(ctx, `
		INSERT INTO referrals (referrer_telegram_id, referee_telegram_id, reward_wei, reward_paid, reward_paid_at, created_at)
		VALUES ($1, $2, $3::numeric, $4, $5, $6) RETURNING id`,
		referral.ReferrerTelegramID, referral.RefereeTelegramID, money.ToDB(referral.RewardWei),
		referral.RewardPaid, referral.RewardPaidAt, referral.CreatedAt).Scan(&referral.ID)
}

func (r *ReferralRepository) GetByRefereeTelegramID(ctx context.Context, refereeTelegramID int64) (*models.Referral, error) {
	return scanReferral(r.pool.QueryRow(ctx, referralSelect+` WHERE referee_telegram_id = $1`, refereeTelegramID))
}

func (r *ReferralRepository) ExistsByRefereeTelegramID(ctx context.Context, refereeTelegramID int64) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM referrals WHERE referee_telegram_id = $1)`, refereeTelegramID).Scan(&exists)
	return exists, err
}

func (r *ReferralRepository) GetByReferrerTelegramID(ctx context.Context, referrerTelegramID int64, skip, limit int64) ([]*models.Referral, error) {
	rows, err := r.pool.Query(ctx, referralSelect+` WHERE referrer_telegram_id = $1 ORDER BY created_at DESC OFFSET $2 LIMIT $3`, referrerTelegramID, skip, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReferrals(rows)
}

func (r *ReferralRepository) CountByReferrer(ctx context.Context, referrerTelegramID int64) (int64, error) {
	var count int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM referrals WHERE referrer_telegram_id = $1`, referrerTelegramID).Scan(&count)
	return count, err
}

// GetUnpaidByReferee returns the pending reward for a referee, used to vest it
// after the referee's first real deposit.
func (r *ReferralRepository) GetUnpaidByReferee(ctx context.Context, refereeTelegramID int64) (*models.Referral, error) {
	referral, err := r.GetByRefereeTelegramID(ctx, refereeTelegramID)
	if err != nil || referral == nil {
		return nil, err
	}
	if referral.RewardPaid {
		return nil, nil
	}
	return referral, nil
}

// MarkRewardPaid flips a single referral so a reward can only vest once.
func (r *ReferralRepository) MarkRewardPaid(ctx context.Context, refereeTelegramID int64, at time.Time) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE referrals SET reward_paid = TRUE, reward_paid_at = $1
		WHERE referee_telegram_id = $2 AND reward_paid = FALSE`, at, refereeTelegramID)
	return tag.RowsAffected() > 0, err
}

func (r *ReferralRepository) SumPaidRewardsWei(ctx context.Context, referrerTelegramID int64) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(reward_wei), 0)::text FROM referrals
		WHERE referrer_telegram_id = $1 AND reward_paid = TRUE`, referrerTelegramID))
}

const referralSelect = `SELECT id, referrer_telegram_id, referee_telegram_id, reward_wei::text, reward_paid, reward_paid_at, created_at FROM referrals`

func scanReferral(row pgx.Row) (*models.Referral, error) {
	var referral models.Referral
	var reward string
	err := row.Scan(&referral.ID, &referral.ReferrerTelegramID, &referral.RefereeTelegramID, &reward,
		&referral.RewardPaid, &referral.RewardPaidAt, &referral.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if referral.RewardWei, err = money.FromDB(reward); err != nil {
		return nil, err
	}
	return &referral, nil
}

func scanReferrals(rows pgx.Rows) ([]*models.Referral, error) {
	referrals := make([]*models.Referral, 0)
	for rows.Next() {
		referral, err := scanReferral(rows)
		if err != nil {
			return nil, err
		}
		referrals = append(referrals, referral)
	}
	return referrals, rows.Err()
}
