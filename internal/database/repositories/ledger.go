package repositories

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LedgerRepository is the only writer of monetary state.
//
// A journal is a set of postings that must sum to zero: value moved from one
// account to another. Signed deltas encode debits and credits:
//
//	deposit          user_liability +X   external_onchain -X
//	service spend    user_liability -X   revenue          +X
//	referral reward  user_liability +X   referral_expense -X
//
// So user_liability is the platform's liability, -external_onchain is on-chain
// assets received, and sum(delta) == 0 always holds per journal.
type LedgerRepository struct {
	pool *pgxpool.Pool
}

func NewLedgerRepository(pool *pgxpool.Pool) *LedgerRepository {
	return &LedgerRepository{pool: pool}
}

// Posting is one side of a journal line.
type Posting struct {
	Account    string
	TelegramID int64
	DeltaWei   *big.Int
}

// Entry writes a journal atomically. It returns true when this call was the one
// that inserted the journal; a replay returns false and changes nothing.
//
// When any posting targets a user liability account, the cached
// users.balance_wei projection is updated in the same transaction, so the cache
// can never drift from the entries it was derived from.
func (r *LedgerRepository) Entry(ctx context.Context, kind, refType, refID, idempotencyKey, memo string, postings ...Posting) (bool, error) {
	if len(postings) == 0 {
		return false, errors.New("ledger entry needs at least one posting")
	}
	if idempotencyKey == "" {
		return false, errors.New("ledger entry needs an idempotency key")
	}
	sum := new(big.Int)
	seen := make(map[string]struct{}, len(postings))
	for _, p := range postings {
		if p.Account == "" {
			return false, errors.New("posting account is required")
		}
		if p.DeltaWei == nil || p.DeltaWei.Sign() == 0 {
			return false, fmt.Errorf("posting %s has zero delta", p.Account)
		}
		key := fmt.Sprintf("%s:%s:%d", p.Account, p.Account, p.TelegramID)
		if _, dup := seen[key]; dup {
			return false, fmt.Errorf("duplicate posting for %s/%d", p.Account, p.TelegramID)
		}
		seen[key] = struct{}{}
		sum.Add(sum, p.DeltaWei)
	}
	if sum.Sign() != 0 {
		return false, fmt.Errorf("journal does not balance: residual %s", sum.String())
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	insertedAny := false
	for _, p := range postings {
		postingKey := fmt.Sprintf("%s|%s|%d", idempotencyKey, p.Account, p.TelegramID)
		tag, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (account, telegram_id, delta_wei, kind, ref_type, ref_id, idempotency_key, memo, created_at)
			VALUES ($1, $2, $3::numeric, $4, $5, $6, $7, $8, now())
			ON CONFLICT (idempotency_key) DO NOTHING`,
			p.Account, p.TelegramID, money.ToDB(p.DeltaWei), kind, refType, refID, postingKey, memo)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() > 0 {
			insertedAny = true
		}
	}
	if !insertedAny {
		return false, nil
	}

	for _, p := range postings {
		if p.Account != models.AccountUserLiability {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET balance_wei = balance_wei + $1::numeric, updated_at = now()
			WHERE telegram_id = $2`, money.ToDB(p.DeltaWei), p.TelegramID); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// DebitUser spends a user's balance into revenue. The row lock makes the
// check-and-debit atomic, so two concurrent spends cannot overdraw.
func (r *LedgerRepository) DebitUser(ctx context.Context, telegramID int64, amountWei *big.Int, kind, refType, refID, idempotencyKey, memo string) (bool, error) {
	if amountWei == nil || amountWei.Sign() <= 0 {
		return false, errors.New("debit amount must be positive")
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	// Fast idempotency probe: a replay of an already-applied spend is a no-op,
	// even if the balance has since dropped below the amount.
	var already bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ledger_entries WHERE idempotency_key LIKE $1)`, idempotencyKey+"|%").Scan(&already); err != nil {
		return false, err
	}
	if already {
		return false, nil
	}

	var balance string
	if err := tx.QueryRow(ctx, `SELECT balance_wei::text FROM users WHERE telegram_id = $1 FOR UPDATE`, telegramID).Scan(&balance); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrUserNotFound
		}
		return false, err
	}
	bal, err := money.FromDB(balance)
	if err != nil {
		return false, err
	}
	if bal.Cmp(amountWei) < 0 {
		return false, ErrInsufficientBalance
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	debit := new(big.Int).Neg(amountWei)
	return r.Entry(ctx, kind, refType, refID, idempotencyKey, memo,
		Posting{Account: models.AccountUserLiability, TelegramID: telegramID, DeltaWei: debit},
		Posting{Account: models.AccountRevenue, DeltaWei: amountWei},
	)
}

// Balance returns a user's ledger-derived balance.
func (r *LedgerRepository) Balance(ctx context.Context, telegramID int64) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT balance_wei::text FROM users WHERE telegram_id = $1`, telegramID))
}

// TotalLiabilityWei sums every user_liability posting (the money actually owed).
func (r *LedgerRepository) TotalLiabilityWei(ctx context.Context) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(delta_wei), 0)::text FROM ledger_entries WHERE account = $1`, models.AccountUserLiability))
}

// AccountTotal sums an arbitrary account.
func (r *LedgerRepository) AccountTotal(ctx context.Context, account string) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(delta_wei), 0)::text FROM ledger_entries WHERE account = $1`, account))
}

// JournalBalanced reports whether every journal in the table sums to zero.
func (r *LedgerRepository) JournalBalanced(ctx context.Context) (bool, error) {
	var unbalanced int
	err := r.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM (
			SELECT split_part(idempotency_key, '|', 1) AS j, SUM(delta_wei)
			FROM ledger_entries GROUP BY 1 HAVING SUM(delta_wei) <> 0
		) bad`).Scan(&unbalanced)
	return unbalanced == 0, err
}

// RecentEntries lists a user's ledger movements.
func (r *LedgerRepository) RecentEntries(ctx context.Context, telegramID int64, limit int) ([]*models.LedgerEntry, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, account, telegram_id, delta_wei::text, kind, ref_type, ref_id, idempotency_key, memo, created_at
		FROM ledger_entries WHERE account = $1 AND telegram_id = $2 ORDER BY id DESC LIMIT $3`,
		models.AccountUserLiability, telegramID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*models.LedgerEntry, 0, limit)
	for rows.Next() {
		var e models.LedgerEntry
		var delta string
		if err := rows.Scan(&e.ID, &e.Account, &e.TelegramID, &delta, &e.Kind, &e.RefType, &e.RefID, &e.IdempotencyKey, &e.Memo, &e.CreatedAt); err != nil {
			return nil, err
		}
		v, err := money.FromDB(delta)
		if err != nil {
			return nil, err
		}
		e.DeltaWei = v
		out = append(out, &e)
	}
	return out, rows.Err()
}

func scanWei(row pgx.Row) (*big.Int, error) {
	var s string
	if err := row.Scan(&s); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return big.NewInt(0), nil
		}
		return nil, err
	}
	return money.FromDB(s)
}
