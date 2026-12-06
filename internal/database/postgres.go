package database

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

type Postgres struct {
	pool   *pgxpool.Pool
	logger *zap.Logger
}

func NewPostgres(ctx context.Context, databaseURL string, logger *zap.Logger) (*Postgres, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 20
	cfg.MinConns = 2
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnIdleTime = 30 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}

	db := &Postgres{pool: pool, logger: logger}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := db.initSchema(ctx); err != nil {
		pool.Close()
		return nil, err
	}

	logger.Info("Connected to PostgreSQL")
	return db, nil
}

func (p *Postgres) Pool() *pgxpool.Pool { return p.pool }

func (p *Postgres) Close() {
	p.logger.Info("Closing PostgreSQL connection")
	p.pool.Close()
}

// schemaStatements is the full, idempotent schema. Amounts are NUMERIC(78,0)
// base units; no floating-point column stores money.
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS users (
		id BIGSERIAL PRIMARY KEY,
		telegram_id BIGINT NOT NULL UNIQUE,
		username TEXT NOT NULL DEFAULT '',
		first_name TEXT NOT NULL DEFAULT '',
		last_name TEXT NOT NULL DEFAULT '',
		referral_code TEXT NOT NULL UNIQUE,
		referred_by BIGINT NOT NULL DEFAULT 0,
		referral_reward_claimed BOOLEAN NOT NULL DEFAULT FALSE,
		is_admin BOOLEAN NOT NULL DEFAULT FALSE,
		balance_wei NUMERIC(78,0) NOT NULL DEFAULT 0,
		wallet_index BIGINT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL,
		updated_at TIMESTAMPTZ NOT NULL,
		last_active_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_users_referred_by ON users (referred_by)`,
	`CREATE INDEX IF NOT EXISTS idx_users_created_at ON users (created_at DESC)`,

	`CREATE TABLE IF NOT EXISTS wallets (
		id BIGSERIAL PRIMARY KEY,
		telegram_id BIGINT NOT NULL,
		address TEXT NOT NULL UNIQUE,
		address_type TEXT NOT NULL DEFAULT 'user',
		derivation_path TEXT NOT NULL DEFAULT '',
		derivation_index BIGINT NOT NULL,
		salt TEXT NOT NULL DEFAULT '',
		chain_id BIGINT NOT NULL DEFAULT 0,
		factory_address TEXT NOT NULL DEFAULT '',
		init_code_hash TEXT NOT NULL DEFAULT '',
		derivation_version TEXT NOT NULL DEFAULT '',
		deployed_at TIMESTAMPTZ,
		deployment_tx_hash TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_wallets_user_singleton
		ON wallets (telegram_id) WHERE address_type = 'user'`,
	`CREATE INDEX IF NOT EXISTS idx_wallets_source ON wallets (address_type)`,

	`CREATE TABLE IF NOT EXISTS chain_transfers (
		id BIGSERIAL PRIMARY KEY,
		chain_id BIGINT NOT NULL,
		block_number BIGINT NOT NULL,
		block_hash TEXT NOT NULL,
		tx_hash TEXT NOT NULL,
		log_index INTEGER NOT NULL,
		tx_index INTEGER NOT NULL DEFAULT 0,
		token TEXT NOT NULL,
		from_address TEXT NOT NULL,
		to_address TEXT NOT NULL,
		amount_wei NUMERIC(78,0) NOT NULL,
		status TEXT NOT NULL DEFAULT 'detected',
		detected_at TIMESTAMPTZ NOT NULL,
		UNIQUE (chain_id, tx_hash, log_index)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_chain_transfers_to ON chain_transfers (to_address)`,
	`CREATE INDEX IF NOT EXISTS idx_chain_transfers_block ON chain_transfers (block_number)`,
	`CREATE INDEX IF NOT EXISTS idx_chain_transfers_status ON chain_transfers (status)`,

	`CREATE TABLE IF NOT EXISTS block_cursor (
		chain_id BIGINT PRIMARY KEY,
		last_processed_block BIGINT NOT NULL DEFAULT 0,
		last_processed_hash TEXT NOT NULL DEFAULT '',
		updated_at TIMESTAMPTZ NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS invoices (
		id BIGSERIAL PRIMARY KEY,
		external_id TEXT NOT NULL DEFAULT '',
		telegram_id BIGINT NOT NULL DEFAULT 0,
		description TEXT NOT NULL DEFAULT '',
		amount_wei NUMERIC(78,0) NOT NULL,
		received_wei NUMERIC(78,0) NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'pending',
		payment_address TEXT NOT NULL UNIQUE,
		salt TEXT NOT NULL DEFAULT '',
		derivation_path TEXT NOT NULL DEFAULT '',
		chain_id BIGINT NOT NULL,
		expires_at TIMESTAMPTZ NOT NULL,
		paid_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL,
		updated_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_invoices_external_id
		ON invoices (external_id) WHERE external_id <> ''`,
	`CREATE INDEX IF NOT EXISTS idx_invoices_status_expiry ON invoices (status, expires_at)`,
	`CREATE INDEX IF NOT EXISTS idx_invoices_payment_address ON invoices (payment_address)`,

	`CREATE TABLE IF NOT EXISTS deposits (
		id BIGSERIAL PRIMARY KEY,
		telegram_id BIGINT NOT NULL DEFAULT 0,
		transfer_id BIGINT NOT NULL REFERENCES chain_transfers(id),
		invoice_id BIGINT NOT NULL DEFAULT 0,
		tx_hash TEXT NOT NULL,
		log_index INTEGER NOT NULL,
		from_address TEXT NOT NULL,
		to_address TEXT NOT NULL,
		amount_wei NUMERIC(78,0) NOT NULL,
		token TEXT NOT NULL,
		block_number BIGINT NOT NULL,
		block_hash TEXT NOT NULL,
		status TEXT NOT NULL,
		message_id INTEGER NOT NULL DEFAULT 0,
		confirmed_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL,
		UNIQUE (tx_hash, log_index)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_deposits_telegram_created ON deposits (telegram_id, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_deposits_status ON deposits (status)`,
	`CREATE INDEX IF NOT EXISTS idx_deposits_block ON deposits (block_number)`,

	`CREATE TABLE IF NOT EXISTS ledger_entries (
		id BIGSERIAL PRIMARY KEY,
		account TEXT NOT NULL,
		telegram_id BIGINT NOT NULL DEFAULT 0,
		delta_wei NUMERIC(78,0) NOT NULL,
		kind TEXT NOT NULL,
		ref_type TEXT NOT NULL DEFAULT '',
		ref_id TEXT NOT NULL DEFAULT '',
		idempotency_key TEXT NOT NULL UNIQUE,
		memo TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_ledger_account_user ON ledger_entries (account, telegram_id, id DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_ledger_ref ON ledger_entries (ref_type, ref_id)`,

	`CREATE TABLE IF NOT EXISTS sweeps (
		id BIGSERIAL PRIMARY KEY,
		telegram_id BIGINT NOT NULL DEFAULT 0,
		wallet_id BIGINT NOT NULL,
		wallet_address TEXT NOT NULL,
		collector TEXT NOT NULL,
		tx_hash TEXT NOT NULL,
		salt TEXT NOT NULL DEFAULT '',
		amount_wei NUMERIC(78,0) NOT NULL,
		status TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		block_number BIGINT NOT NULL DEFAULT 0,
		confirmed_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL,
		UNIQUE (tx_hash)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_sweeps_status ON sweeps (status)`,

	`CREATE TABLE IF NOT EXISTS referrals (
		id BIGSERIAL PRIMARY KEY,
		referrer_telegram_id BIGINT NOT NULL,
		referee_telegram_id BIGINT NOT NULL UNIQUE,
		reward_wei NUMERIC(78,0) NOT NULL,
		reward_paid BOOLEAN NOT NULL DEFAULT FALSE,
		reward_paid_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_referrals_referrer ON referrals (referrer_telegram_id, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_referrals_unpaid ON referrals (reward_paid) WHERE reward_paid = FALSE`,

	`CREATE TABLE IF NOT EXISTS system_state (
		id TEXT PRIMARY KEY,
		next_derivation_index BIGINT NOT NULL DEFAULT 0,
		last_sweep_at TIMESTAMPTZ,
		total_swept_wei NUMERIC(78,0) NOT NULL DEFAULT 0,
		last_processed_block BIGINT NOT NULL DEFAULT 0,
		sweep_schedule_enabled BOOLEAN NOT NULL DEFAULT FALSE
	)`,

	`CREATE TABLE IF NOT EXISTS api_keys (
		id BIGSERIAL PRIMARY KEY,
		name TEXT NOT NULL,
		key_hash TEXT NOT NULL UNIQUE,
		key_prefix TEXT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL,
		last_used_at TIMESTAMPTZ,
		revoked_at TIMESTAMPTZ
	)`,

	`CREATE TABLE IF NOT EXISTS webhook_endpoints (
		id BIGSERIAL PRIMARY KEY,
		url TEXT NOT NULL,
		secret TEXT NOT NULL,
		active BOOLEAN NOT NULL DEFAULT TRUE,
		last_error TEXT NOT NULL DEFAULT '',
		failure_count INTEGER NOT NULL DEFAULT 0,
		created_at TIMESTAMPTZ NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS webhook_deliveries (
		id BIGSERIAL PRIMARY KEY,
		endpoint_id BIGINT NOT NULL REFERENCES webhook_endpoints(id) ON DELETE CASCADE,
		event_type TEXT NOT NULL,
		payload JSONB NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		next_attempt_at TIMESTAMPTZ NOT NULL,
		last_status_code INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		delivered_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_pending
		ON webhook_deliveries (next_attempt_at) WHERE delivered_at IS NULL`,

	`CREATE TABLE IF NOT EXISTS reconciliation_runs (
		id BIGSERIAL PRIMARY KEY,
		liability_wei NUMERIC(78,0) NOT NULL,
		collector_wei NUMERIC(78,0) NOT NULL,
		unprocessed_wei NUMERIC(78,0) NOT NULL,
		difference_wei NUMERIC(78,0) NOT NULL,
		collector_address TEXT NOT NULL,
		healthy BOOLEAN NOT NULL,
		created_at TIMESTAMPTZ NOT NULL
	)`,
}

func (p *Postgres) initSchema(ctx context.Context) error {
	for _, statement := range schemaStatements {
		if _, err := p.pool.Exec(ctx, strings.TrimSpace(statement)); err != nil {
			return err
		}
	}
	return nil
}
