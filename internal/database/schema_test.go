package database_test

import (
	"context"
	"testing"

	"github.com/verssache/bepsweep/internal/database"
	"github.com/verssache/bepsweep/internal/dbtest"
	"go.uber.org/zap"
)

func TestSchemaAppliesAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)

	// A second run must be a no-op; the schema is the migration.
	db2, err := database.NewPostgres(ctx, dbtest.URL(t), zap.NewNop())
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	db2.Close()

	required := []string{
		"users", "wallets", "chain_transfers", "block_cursor", "invoices",
		"deposits", "ledger_entries", "sweeps", "referrals", "api_keys",
		"webhook_endpoints", "webhook_deliveries", "reconciliation_runs",
	}
	for _, table := range required {
		var exists bool
		if err := db.Pool().QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("table %s missing", table)
		}
	}

	// Money must never be stored as a float.
	for _, col := range []struct{ table, column string }{
		{"users", "balance_wei"},
		{"invoices", "amount_wei"},
		{"deposits", "amount_wei"},
		{"ledger_entries", "delta_wei"},
	} {
		var typ string
		if err := db.Pool().QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_name=$1 AND column_name=$2`, col.table, col.column).Scan(&typ); err != nil {
			t.Fatalf("%s.%s: %v", col.table, col.column, err)
		}
		if typ != "numeric" {
			t.Fatalf("%s.%s type = %s, want numeric", col.table, col.column, typ)
		}
	}
}
