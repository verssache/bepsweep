package repositories

import (
	"context"
	"time"

	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// APIKeyRepository stores only key hashes; plaintext is shown once at creation.
type APIKeyRepository struct {
	pool *pgxpool.Pool
}

func NewAPIKeyRepository(pool *pgxpool.Pool) *APIKeyRepository {
	return &APIKeyRepository{pool: pool}
}

func (r *APIKeyRepository) Create(ctx context.Context, k *models.APIKey) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO api_keys (name, key_hash, key_prefix, created_at) VALUES ($1, $2, $3, $4) RETURNING id`,
		k.Name, k.KeyHash, k.KeyPrefix, time.Now()).Scan(&id)
	return id, err
}

// Touch records use and returns the key when it is live.
func (r *APIKeyRepository) Touch(ctx context.Context, keyHash string) (*models.APIKey, error) {
	var k models.APIKey
	err := r.pool.QueryRow(ctx, `
		UPDATE api_keys SET last_used_at = now()
		WHERE key_hash = $1 AND revoked_at IS NULL
		RETURNING id, name, key_hash, key_prefix, created_at, last_used_at, revoked_at`, keyHash).
		Scan(&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &k, nil
}

func (r *APIKeyRepository) List(ctx context.Context) ([]*models.APIKey, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, name, key_hash, key_prefix, created_at, last_used_at, revoked_at
		FROM api_keys ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.APIKey, 0)
	for rows.Next() {
		var k models.APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, &k)
	}
	return out, rows.Err()
}

func (r *APIKeyRepository) Revoke(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, id)
	return err
}

// WebhookRepository owns endpoints and the durable delivery queue.
type WebhookRepository struct {
	pool *pgxpool.Pool
}

func NewWebhookRepository(pool *pgxpool.Pool) *WebhookRepository {
	return &WebhookRepository{pool: pool}
}

func (r *WebhookRepository) CreateEndpoint(ctx context.Context, url, secret string) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `INSERT INTO webhook_endpoints (url, secret, created_at) VALUES ($1, $2, now()) RETURNING id`, url, secret).Scan(&id)
	return id, err
}

func (r *WebhookRepository) ListActiveEndpoints(ctx context.Context) ([]*models.WebhookEndpoint, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, url, secret, active, last_error, failure_count, created_at
		FROM webhook_endpoints WHERE active = TRUE ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.WebhookEndpoint, 0)
	for rows.Next() {
		var e models.WebhookEndpoint
		if err := rows.Scan(&e.ID, &e.URL, &e.Secret, &e.Active, &e.LastError, &e.FailureCnt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &e)
	}
	return out, rows.Err()
}

func (r *WebhookRepository) ListEndpoints(ctx context.Context) ([]*models.WebhookEndpoint, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, url, secret, active, last_error, failure_count, created_at
		FROM webhook_endpoints ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.WebhookEndpoint, 0)
	for rows.Next() {
		var e models.WebhookEndpoint
		if err := rows.Scan(&e.ID, &e.URL, &e.Secret, &e.Active, &e.LastError, &e.FailureCnt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &e)
	}
	return out, rows.Err()
}

func (r *WebhookRepository) DisableEndpoint(ctx context.Context, id int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE webhook_endpoints SET active = FALSE WHERE id = $1`, id)
	return err
}

// Enqueue fans one event out to every active endpoint.
func (r *WebhookRepository) Enqueue(ctx context.Context, eventType string, payload []byte, now time.Time) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (endpoint_id, event_type, payload, next_attempt_at, created_at)
		SELECT id, $1, $2::jsonb, $3, $3 FROM webhook_endpoints WHERE active = TRUE`,
		eventType, string(payload), now)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// DueDeliveries claims a batch with SKIP LOCKED so multiple workers never
// deliver the same event twice.
func (r *WebhookRepository) DueDeliveries(ctx context.Context, now time.Time, limit int) ([]*models.WebhookDelivery, error) {
	rows, err := r.pool.Query(ctx, `
		UPDATE webhook_deliveries d SET next_attempt_at = $1 + interval '60 seconds'
		WHERE d.id IN (
			SELECT id FROM webhook_deliveries
			WHERE delivered_at IS NULL AND next_attempt_at <= $1
			ORDER BY next_attempt_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		RETURNING d.id, d.endpoint_id, d.event_type, d.payload, d.attempts, d.next_attempt_at, d.last_status_code, d.last_error, d.delivered_at, d.created_at`,
		now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.WebhookDelivery, 0)
	for rows.Next() {
		var d models.WebhookDelivery
		if err := rows.Scan(&d.ID, &d.EndpointID, &d.EventType, &d.Payload, &d.Attempts, &d.NextAttemptAt,
			&d.LastStatusCode, &d.LastError, &d.DeliveredAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &d)
	}
	return out, rows.Err()
}

// Endpoint returns one endpoint by id.
func (r *WebhookRepository) Endpoint(ctx context.Context, id int64) (*models.WebhookEndpoint, error) {
	var e models.WebhookEndpoint
	err := r.pool.QueryRow(ctx, `
		SELECT id, url, secret, active, last_error, failure_count, created_at
		FROM webhook_endpoints WHERE id = $1`, id).
		Scan(&e.ID, &e.URL, &e.Secret, &e.Active, &e.LastError, &e.FailureCnt, &e.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return &e, err
}

func (r *WebhookRepository) MarkDelivered(ctx context.Context, id int64, statusCode int, at time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE webhook_deliveries SET delivered_at = $1, attempts = attempts + 1, last_status_code = $2, last_error = ''
		WHERE id = $3`, at, statusCode, id)
	return err
}

// MarkRetry schedules the next attempt with exponential backoff, capped at 1h.
func (r *WebhookRepository) MarkRetry(ctx context.Context, id int64, attempts int, statusCode int, errMsg string, retryAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE webhook_deliveries SET attempts = $1, last_status_code = $2, last_error = $3, next_attempt_at = $4
		WHERE id = $5`, attempts, statusCode, errMsg, retryAt, id)
	return err
}

// ReconciliationRepository stores liability snapshots.
type ReconciliationRepository struct {
	pool *pgxpool.Pool
}

func NewReconciliationRepository(pool *pgxpool.Pool) *ReconciliationRepository {
	return &ReconciliationRepository{pool: pool}
}

func (r *ReconciliationRepository) Save(ctx context.Context, run *models.ReconciliationRun) (int64, error) {
	var id int64
	err := r.pool.QueryRow(ctx, `
		INSERT INTO reconciliation_runs (liability_wei, collector_wei, unprocessed_wei, difference_wei, collector_address, healthy, created_at)
		VALUES ($1::numeric, $2::numeric, $3::numeric, $4::numeric, $5, $6, $7) RETURNING id`,
		money.ToDB(run.LiabilityWei), money.ToDB(run.CollectorWei), money.ToDB(run.UnprocessedWei),
		money.ToDB(run.DifferenceWei), run.CollectorAddress, run.Healthy, run.CreatedAt).Scan(&id)
	return id, err
}

func (r *ReconciliationRepository) Latest(ctx context.Context) (*models.ReconciliationRun, error) {
	var run models.ReconciliationRun
	var liability, collector, unprocessed, diff string
	err := r.pool.QueryRow(ctx, `
		SELECT id, liability_wei::text, collector_wei::text, unprocessed_wei::text, difference_wei::text,
		       collector_address, healthy, created_at
		FROM reconciliation_runs ORDER BY id DESC LIMIT 1`).
		Scan(&run.ID, &liability, &collector, &unprocessed, &diff, &run.CollectorAddress, &run.Healthy, &run.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if run.LiabilityWei, err = money.FromDB(liability); err != nil {
		return nil, err
	}
	if run.CollectorWei, err = money.FromDB(collector); err != nil {
		return nil, err
	}
	if run.UnprocessedWei, err = money.FromDB(unprocessed); err != nil {
		return nil, err
	}
	if run.DifferenceWei, err = money.FromDB(diff); err != nil {
		return nil, err
	}
	return &run, nil
}
