package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"

	"go.uber.org/zap"
)

var (
	ErrInvoiceNotFound  = errors.New("invoice not found")
	ErrInvoiceAmount    = errors.New("invoice amount must be positive")
	ErrInvoiceDuplicate = errors.New("invoice external id already exists")
	ErrAPIKeyInvalid    = errors.New("invalid api key")
)

// InvoiceService creates payment intents and exposes merchant-facing views.
type InvoiceService struct {
	invoices    *repositories.InvoiceRepository
	wallets     *WalletService
	settlements *repositories.SettlementRepository
	users       *repositories.UserRepository
	ledger      *repositories.LedgerRepository
	cfg         *config.Config
	logger      *zap.Logger
	notifier    Notifier
	events      *EventPublisher
}

func NewInvoiceService(
	invoices *repositories.InvoiceRepository,
	wallets *WalletService,
	settlements *repositories.SettlementRepository,
	users *repositories.UserRepository,
	ledger *repositories.LedgerRepository,
	cfg *config.Config,
	logger *zap.Logger,
) *InvoiceService {
	return &InvoiceService{
		invoices: invoices, wallets: wallets, settlements: settlements,
		users: users, ledger: ledger, cfg: cfg, logger: logger,
	}
}

func (s *InvoiceService) SetNotifier(n Notifier) { s.notifier = n }

// SetEventPublisher enables invoice.created webhooks.
func (s *InvoiceService) SetEventPublisher(p *EventPublisher) { s.events = p }

// CreateInvoiceInput is the validated merchant request.
type CreateInvoiceInput struct {
	ExternalID  string
	TelegramID  int64
	Description string
	Amount      *big.Int
	TTL         time.Duration
}

// CreateInvoice reserves a fresh CREATE2 address and stores the payment intent.
func (s *InvoiceService) CreateInvoice(ctx context.Context, in CreateInvoiceInput) (*models.Invoice, error) {
	if in.Amount == nil || in.Amount.Sign() <= 0 {
		return nil, ErrInvoiceAmount
	}
	if in.TTL <= 0 {
		in.TTL = s.cfg.API.InvoiceTTL
	}
	if in.ExternalID != "" {
		existing, err := s.invoices.GetByExternalID(ctx, in.ExternalID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, ErrInvoiceDuplicate
		}
	}

	wallet, err := s.wallets.AllocateInvoiceAddress(ctx, in.TelegramID)
	if err != nil {
		return nil, fmt.Errorf("allocate invoice address: %w", err)
	}
	now := time.Now()
	inv := &models.Invoice{
		ExternalID:     in.ExternalID,
		TelegramID:     in.TelegramID,
		Description:    in.Description,
		AmountWei:      in.Amount,
		ReceivedWei:    money.Zero(),
		Status:         models.InvoiceStatusPending,
		PaymentAddress: wallet.Address,
		Salt:           wallet.Salt,
		DerivationPath: wallet.DerivationPath,
		ChainID:        wallet.ChainID,
		ExpiresAt:      now.Add(in.TTL),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	id, err := s.invoices.CreateWithAddress(ctx, inv, wallet)
	if err != nil {
		return nil, err
	}
	inv.ID = id
	s.logger.Info("Invoice created",
		zap.Int64("invoice", inv.ID),
		zap.String("address", inv.PaymentAddress),
		zap.String("amount", money.FormatFull(inv.AmountWei)))
	if s.events != nil {
		s.events.PublishInvoice(ctx, models.WebhookEventInvoiceCreated, inv)
	}
	return inv, nil
}

func (s *InvoiceService) GetInvoice(ctx context.Context, id int64) (*models.Invoice, error) {
	inv, err := s.invoices.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, ErrInvoiceNotFound
	}
	return inv, nil
}

func (s *InvoiceService) GetInvoiceByExternalID(ctx context.Context, externalID string) (*models.Invoice, error) {
	inv, err := s.invoices.GetByExternalID(ctx, externalID)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, ErrInvoiceNotFound
	}
	return inv, nil
}

func (s *InvoiceService) ListUserInvoices(ctx context.Context, telegramID int64, limit int) ([]*models.Invoice, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	return s.invoices.ListByTelegramID(ctx, telegramID, limit)
}

// ApiKeyService issues and verifies merchant API keys. Only the hash is stored.
type APIKeyService struct {
	keys   *repositories.APIKeyRepository
	logger *zap.Logger
}

func NewAPIKeyService(keys *repositories.APIKeyRepository, logger *zap.Logger) *APIKeyService {
	return &APIKeyService{keys: keys, logger: logger}
}

// Issue returns the plaintext key exactly once.
func (s *APIKeyService) Issue(ctx context.Context, name string) (string, *models.APIKey, error) {
	raw, err := newSecret(24)
	if err != nil {
		return "", nil, err
	}
	key := "bepsweep_" + raw
	hash := hashAPIKey(key)
	id, err := s.keys.Create(ctx, &models.APIKey{
		Name:      name,
		KeyHash:   hash,
		KeyPrefix: key[:12],
	})
	if err != nil {
		return "", nil, err
	}
	s.logger.Info("API key issued", zap.Int64("id", id), zap.String("name", name), zap.String("prefix", key[:12]))
	return key, &models.APIKey{ID: id, Name: name, KeyHash: hash, KeyPrefix: key[:12]}, nil
}

// Verify resolves a bearer token to a live key.
func (s *APIKeyService) Verify(ctx context.Context, token string) (*models.APIKey, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "bepsweep_") {
		return nil, ErrAPIKeyInvalid
	}
	key, err := s.keys.Touch(ctx, hashAPIKey(token))
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, ErrAPIKeyInvalid
	}
	return key, nil
}

func (s *APIKeyService) List(ctx context.Context) ([]*models.APIKey, error) { return s.keys.List(ctx) }
func (s *APIKeyService) Revoke(ctx context.Context, id int64) error         { return s.keys.Revoke(ctx, id) }

func hashAPIKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
