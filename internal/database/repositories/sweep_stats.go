package repositories

import (
	"context"
	"encoding/json"
	"math/big"

	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5/pgxpool"
)

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }

// SumConfirmedSweepsWei totals CREATE2 sweep transactions that succeeded.
func (r *SweepRepository) SumConfirmedSweepsWei(ctx context.Context) (*big.Int, error) {
	return scanWei(r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount_wei), 0)::text FROM sweeps WHERE status = $1`, "confirmed"))
}

var _ = money.ToDB
var _ = pgxpool.Pool{}
