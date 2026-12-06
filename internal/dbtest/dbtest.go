// Package dbtest provides a shared, serialized Postgres harness for tests.
//
// Go runs package test binaries in parallel, so two packages truncating the same
// tables will corrupt each other. Every harness acquires a Postgres advisory
// lock held for the whole test, which serializes DB suites without forcing
// `-p 1`.
package dbtest

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/verssache/bepsweep/internal/database"
	"go.uber.org/zap"
)

// lockKey is an arbitrary constant identifying the test suite.
const lockKey int64 = 0x6f6d6e695f746573 // "bepsweep_tes"

// URL returns TEST_DATABASE_URL or skips the test.
func URL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	return url
}

// Tables is the truncation set, ordered so dependent rows go first.
var Tables = []string{
	"webhook_deliveries", "webhook_endpoints", "reconciliation_runs",
	"ledger_entries", "deposits", "chain_transfers", "invoices", "sweeps",
	"referrals", "wallets", "users", "api_keys", "block_cursor", "system_state",
}

// Open connects to TEST_DATABASE_URL, serializes the suite, truncates tables and
// returns a ready database. It skips the test when the variable is unset.
func Open(t *testing.T) *database.Postgres {
	t.Helper()
	url := URL(t)
	ctx := context.Background()
	lockPool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect lock pool: %v", err)
	}
	conn, err := lockPool.Acquire(ctx)
	if err != nil {
		lockPool.Close()
		t.Fatalf("acquire lock conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		conn.Release()
		lockPool.Close()
		t.Fatalf("advisory lock: %v", err)
	}

	db, dbErr := database.NewPostgres(ctx, url, zap.NewNop())
	if dbErr != nil {
		conn.Release()
		lockPool.Close()
		t.Fatalf("connect: %v", dbErr)
	}

	t.Cleanup(func() {
		db.Close()
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)
		conn.Release()
		lockPool.Close()
	})

	for _, table := range Tables {
		if _, err := db.Pool().Exec(ctx, "TRUNCATE "+table+" RESTART IDENTITY CASCADE"); err != nil {
			t.Fatalf("truncate %s: %v", table, err)
		}
	}
	return db
}
