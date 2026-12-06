package services

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/observability"

	"go.uber.org/zap"
)

// WebhookDispatcher delivers queued events with HMAC signatures and exponential
// backoff. Deliveries are claimed with SKIP LOCKED so they are at-most-once per
// tick and never duplicated across workers.
type WebhookDispatcher struct {
	repo    *repositories.WebhookRepository
	client  *http.Client
	cfg     *config.WebhookConfig
	metrics *observability.Metrics
	logger  *zap.Logger
}

func NewWebhookDispatcher(repo *repositories.WebhookRepository, cfg *config.WebhookConfig, metrics *observability.Metrics, logger *zap.Logger) *WebhookDispatcher {
	return &WebhookDispatcher{
		repo:    repo,
		client:  &http.Client{Timeout: cfg.Timeout},
		cfg:     cfg,
		metrics: metrics,
		logger:  logger,
	}
}

// Run drains due deliveries every few seconds until ctx is cancelled.
func (d *WebhookDispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := d.Tick(ctx); err != nil {
				d.logger.Warn("Webhook dispatch tick failed", zap.Error(err))
			}
		}
	}
}

// Tick claims and attempts every delivery that is due.
func (d *WebhookDispatcher) Tick(ctx context.Context) error {
	due, err := d.repo.DueDeliveries(ctx, time.Now(), 50)
	if err != nil {
		return err
	}
	for _, delivery := range due {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := d.deliver(ctx, delivery); err != nil {
			d.logger.Warn("Webhook delivery error",
				zap.Int64("delivery", delivery.ID),
				zap.Int64("endpoint", delivery.EndpointID),
				zap.Error(err))
		}
	}
	return nil
}

func (d *WebhookDispatcher) deliver(ctx context.Context, delivery *models.WebhookDelivery) error {
	endpoint, err := d.repo.Endpoint(ctx, delivery.EndpointID)
	if err != nil {
		return err
	}
	if endpoint == nil || !endpoint.Active {
		return d.repo.MarkDelivered(ctx, delivery.ID, 410, time.Now())
	}

	attempts := delivery.Attempts + 1
	statusCode, errMsg := d.post(ctx, endpoint, delivery)
	if errMsg == "" && statusCode >= 200 && statusCode < 300 {
		d.metrics.WebhooksDelivered.Inc()
		return d.repo.MarkDelivered(ctx, delivery.ID, statusCode, time.Now())
	}

	if attempts >= d.cfg.MaxAttempts {
		d.metrics.WebhooksFailed.Inc()
		d.logger.Error("Webhook exhausted retries",
			zap.Int64("delivery", delivery.ID),
			zap.String("url", endpoint.URL),
			zap.Int("status", statusCode),
			zap.String("error", errMsg))
		return d.repo.MarkRetry(ctx, delivery.ID, attempts, statusCode, truncate(errMsg, 500), time.Now().Add(24*time.Hour))
	}

	backoff := time.Duration(1<<min(attempts, 10)) * time.Second
	return d.repo.MarkRetry(ctx, delivery.ID, attempts, statusCode, truncate(errMsg, 500), time.Now().Add(backoff))
}

func (d *WebhookDispatcher) post(ctx context.Context, endpoint *models.WebhookEndpoint, delivery *models.WebhookDelivery) (int, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.URL, bytes.NewReader(delivery.Payload))
	if err != nil {
		return 0, err.Error()
	}
	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	signature := signWebhook(endpoint.Secret, timestamp, delivery.Payload)

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "bepsweep/webhooks")
	req.Header.Set("X-BepSweep-Event", delivery.EventType)
	req.Header.Set("X-BepSweep-Delivery", fmt.Sprintf("%d", delivery.ID))
	req.Header.Set("X-BepSweep-Timestamp", timestamp)
	req.Header.Set("X-BepSweep-Signature", signature)

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Sprintf("non-2xx: %s", string(body))
	}
	return resp.StatusCode, ""
}

// signWebhook computes the value merchants must verify:
// hex(hmac_sha256(secret, timestamp + "." + body)).
func signWebhook(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookSignature is the reference implementation for consumers.
func VerifyWebhookSignature(secret, timestamp, signature string, body []byte) bool {
	expected := signWebhook(secret, timestamp, body)
	return hmac.Equal([]byte(expected), []byte(signature))
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
