package services

import (
	"context"
	"encoding/json"
	"time"

	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"go.uber.org/zap"
)

// EventPublisher enqueues outbound webhook events for invoice lifecycle changes
// that are not written inside a settlement transaction.
type EventPublisher struct {
	webhooks *repositories.WebhookRepository
	logger   *zap.Logger
}

func NewEventPublisher(webhooks *repositories.WebhookRepository, logger *zap.Logger) *EventPublisher {
	return &EventPublisher{webhooks: webhooks, logger: logger}
}

// InvoicePayload is the public invoice representation used by the API and by
// webhooks, so merchants see exactly the same fields on both paths.
type InvoicePayload struct {
	ID             int64  `json:"id"`
	ExternalID     string `json:"external_id,omitempty"`
	Description    string `json:"description,omitempty"`
	TelegramID     int64  `json:"telegram_id,omitempty"`
	Status         string `json:"status"`
	AmountWei      string `json:"amount_wei"`
	Amount         string `json:"amount"`
	ReceivedWei    string `json:"received_wei"`
	RemainingWei   string `json:"remaining_wei"`
	PaymentAddress string `json:"payment_address"`
	ChainID        int64  `json:"chain_id"`
	ExpiresAt      string `json:"expires_at"`
	PaidAt         string `json:"paid_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

func NewInvoicePayload(inv *models.Invoice) InvoicePayload {
	p := InvoicePayload{
		ID:             inv.ID,
		ExternalID:     inv.ExternalID,
		Description:    inv.Description,
		TelegramID:     inv.TelegramID,
		Status:         string(inv.Status),
		AmountWei:      money.ToDB(inv.AmountWei),
		Amount:         money.FormatFull(inv.AmountWei),
		ReceivedWei:    money.ToDB(inv.ReceivedWei),
		RemainingWei:   money.ToDB(inv.RemainingWei()),
		PaymentAddress: inv.PaymentAddress,
		ChainID:        inv.ChainID,
		ExpiresAt:      inv.ExpiresAt.UTC().Format(time.RFC3339),
		CreatedAt:      inv.CreatedAt.UTC().Format(time.RFC3339),
	}
	if inv.PaidAt != nil {
		p.PaidAt = inv.PaidAt.UTC().Format(time.RFC3339)
	}
	return p
}

// PublishInvoice emits invoice.created / invoice.expired. Paid events are
// emitted atomically by the settlement transaction.
func (p *EventPublisher) PublishInvoice(ctx context.Context, event string, inv *models.Invoice) {
	if p == nil || p.webhooks == nil {
		return
	}
	body, err := json.Marshal(map[string]any{
		"event":      event,
		"invoice":    NewInvoicePayload(inv),
		"emitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		p.logger.Warn("Encode invoice event failed", zap.Error(err))
		return
	}
	if _, err := p.webhooks.Enqueue(ctx, event, body, time.Now()); err != nil {
		p.logger.Warn("Enqueue invoice event failed", zap.String("event", event), zap.Error(err))
	}
}
