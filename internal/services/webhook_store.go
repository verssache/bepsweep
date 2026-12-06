package services

import (
	"context"
	"strings"

	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
)

// WebhookStore is the management facade used by the HTTP API: create endpoints,
// list them, and disable them. Delivery is handled by WebhookDispatcher.
type WebhookStore struct {
	repo *repositories.WebhookRepository
}

func NewWebhookStore(repo *repositories.WebhookRepository) *WebhookStore {
	return &WebhookStore{repo: repo}
}

// CreateEndpoint registers a URL and returns the signing secret once.
func (s *WebhookStore) CreateEndpoint(ctx context.Context, url string) (*models.WebhookEndpoint, string, error) {
	secret, err := newSecret(32)
	if err != nil {
		return nil, "", err
	}
	id, err := s.repo.CreateEndpoint(ctx, strings.TrimSpace(url), secret)
	if err != nil {
		return nil, "", err
	}
	return &models.WebhookEndpoint{ID: id, URL: url, Secret: secret, Active: true}, secret, nil
}

func (s *WebhookStore) ListEndpoints(ctx context.Context) ([]*models.WebhookEndpoint, error) {
	return s.repo.ListEndpoints(ctx)
}

func (s *WebhookStore) Disable(ctx context.Context, id int64) error {
	return s.repo.DisableEndpoint(ctx, id)
}
