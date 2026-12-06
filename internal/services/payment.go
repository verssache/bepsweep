package services

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"

	"go.uber.org/zap"
)

// Notifier is implemented by the Telegram layer. It is optional so the ingest
// and API paths work headless.
type Notifier interface {
	DepositDetected(ctx context.Context, d *models.Deposit, invoice *models.Invoice, minDepositWei *big.Int) (int, error)
	DepositConfirmed(ctx context.Context, d *models.Deposit, invoice *models.Invoice, balanceWei *big.Int) error
	InvoicePaid(ctx context.Context, inv *models.Invoice) error
	Alert(ctx context.Context, text string) error
}

// PaymentService routes observed transfers to the right owner, creates deposit
// rows, and settles them after confirmation. All money movement is delegated to
// the ledger-backed settlement repository.
type PaymentService struct {
	transfers   *repositories.TransferRepository
	deposits    *repositories.DepositRepository
	settlements *repositories.SettlementRepository
	wallets     *repositories.WalletRepository
	invoices    *repositories.InvoiceRepository
	ledger      *repositories.LedgerRepository
	referrals   *repositories.ReferralRepository
	cfg         *config.Config
	metrics     *observability.Metrics
	logger      *zap.Logger
	notifier    Notifier
	events      *EventPublisher
}

func NewPaymentService(
	transfers *repositories.TransferRepository,
	deposits *repositories.DepositRepository,
	settlements *repositories.SettlementRepository,
	wallets *repositories.WalletRepository,
	invoices *repositories.InvoiceRepository,
	ledger *repositories.LedgerRepository,
	referrals *repositories.ReferralRepository,
	cfg *config.Config,
	metrics *observability.Metrics,
	logger *zap.Logger,
) *PaymentService {
	return &PaymentService{
		transfers: transfers, deposits: deposits, settlements: settlements,
		wallets: wallets, invoices: invoices, ledger: ledger, referrals: referrals,
		cfg: cfg, metrics: metrics, logger: logger,
	}
}

// SetNotifier wires Telegram notifications after construction (they depend on
// the bot instance, which depends on handlers).
func (s *PaymentService) SetNotifier(n Notifier) { s.notifier = n }

// SetEventPublisher wires outbound webhook events for changes that are not part
// of a settlement transaction (invoice expiry).
func (s *PaymentService) SetEventPublisher(p *EventPublisher) { s.events = p }

// IngestTransfers is the scanner handler. It persists raw transfers, resolves
// their owner, and opens a pending deposit. It is idempotent: replaying a block
// range produces no duplicate rows and no duplicate notifications.
func (s *PaymentService) IngestTransfers(ctx context.Context, transfers []*models.ChainTransfer) error {
	for _, t := range transfers {
		id, err := s.transfers.Insert(ctx, t)
		if err != nil {
			return fmt.Errorf("insert transfer %s/%d: %w", t.TxHash, t.LogIndex, err)
		}
		if id == 0 {
			continue // already ingested
		}
		t.ID = id
		if err := s.routeTransfer(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

func (s *PaymentService) routeTransfer(ctx context.Context, t *models.ChainTransfer) error {
	wallet, err := s.wallets.GetByAddress(ctx, t.ToAddress)
	if err != nil {
		return err
	}
	if wallet == nil {
		s.metrics.DepositOrphans.Inc()
		s.logger.Warn("Transfer to unknown address",
			zap.String("to", t.ToAddress),
			zap.String("tx", t.TxHash),
			zap.String("amount", money.Format(t.AmountWei)))
		return nil
	}

	deposit := &models.Deposit{
		TelegramID:  wallet.TelegramID,
		TransferID:  t.ID,
		TxHash:      t.TxHash,
		LogIndex:    t.LogIndex,
		FromAddress: t.FromAddress,
		ToAddress:   t.ToAddress,
		AmountWei:   t.AmountWei,
		Token:       t.Token,
		BlockNumber: t.BlockNumber,
		BlockHash:   t.BlockHash,
		Status:      models.TransferStatusDetected,
		CreatedAt:   time.Now(),
	}

	var invoice *models.Invoice
	if wallet.AddressType == models.WalletSourceInvoice {
		invoice, err = s.invoices.GetByPaymentAddress(ctx, t.ToAddress)
		if err != nil {
			return err
		}
		if invoice == nil {
			// Address is ours but its invoice row is gone: treat as orphan and
			// alert, never credit silently.
			s.metrics.DepositOrphans.Inc()
			s.logger.Error("Invoice address without invoice row", zap.String("address", t.ToAddress))
			return nil
		}
		deposit.InvoiceID = invoice.ID
		deposit.TelegramID = invoice.TelegramID
	}

	depositID, err := s.deposits.Create(ctx, deposit)
	if err != nil {
		return fmt.Errorf("create deposit: %w", err)
	}
	if depositID == 0 {
		return nil // duplicate
	}
	deposit.ID = depositID
	s.metrics.DepositsDetected.Inc()

	if s.notifier != nil {
		if msgID, err := s.notifier.DepositDetected(ctx, deposit, invoice, s.cfg.BSC.MinDepositWei); err != nil {
			s.logger.Warn("Deposit notification failed", zap.Int64("deposit", deposit.ID), zap.Error(err))
		} else if msgID > 0 {
			if err := s.deposits.SetMessageID(ctx, deposit.ID, msgID); err != nil {
				s.logger.Warn("Store deposit message id failed", zap.Error(err))
			}
		}
	}
	return nil
}

// ConfirmationState is what the confirmer needs for one deposit.
type ConfirmationState struct {
	Deposit       *models.Deposit
	Invoice       *models.Invoice
	Confirmations int
	Canonical     bool
	ReceiptOK     bool
	Reason        string
}

// ConfirmDeposits settles every deposit that has enough confirmations and whose
// original block is still canonical. A reorged-away deposit is never credited.
func (s *PaymentService) ConfirmDeposits(ctx context.Context, head uint64, inspect func(ctx context.Context, d *models.Deposit) (canonical bool, receiptOK bool, reason string)) error {
	pending, err := s.deposits.GetPending(ctx, 500)
	if err != nil {
		return err
	}
	s.metrics.PendingDeposits.Set(int64(len(pending)))

	for _, d := range pending {
		if d.BlockNumber > head {
			continue
		}
		confirmations := int(head-d.BlockNumber) + 1

		canonical, receiptOK, reason := true, true, ""
		if inspect != nil {
			canonical, receiptOK, reason = inspect(ctx, d)
		}
		if !canonical {
			if err := s.deposits.MarkDropped(ctx, d.ID); err != nil {
				return err
			}
			s.logger.Warn("Deposit dropped by reorg", zap.String("tx", d.TxHash), zap.Uint32("log_index", d.LogIndex), zap.String("reason", reason))
			continue
		}
		if !receiptOK {
			s.logger.Warn("Deposit receipt not verifiable yet", zap.String("tx", d.TxHash), zap.String("reason", reason))
			continue
		}
		if confirmations < s.cfg.BSC.Confirmations {
			continue
		}
		if err := s.settle(ctx, d); err != nil {
			s.logger.Error("Settle deposit failed", zap.String("tx", d.TxHash), zap.Error(err))
		}
	}
	return nil
}

func (s *PaymentService) settle(ctx context.Context, d *models.Deposit) error {
	var invoice *models.Invoice
	creditToBalance := d.InvoiceID == 0
	if d.InvoiceID > 0 {
		var err error
		invoice, err = s.invoices.GetByID(ctx, d.InvoiceID)
		if err != nil {
			return err
		}
		if invoice == nil {
			return fmt.Errorf("invoice %d missing for deposit %d", d.InvoiceID, d.ID)
		}
	}

	// Referral vesting: only a personal deposit above the vest threshold, and
	// only once, can unlock a referral reward.
	var referral *models.Referral
	if creditToBalance && d.AmountWei.Cmp(s.cfg.Referral.VestMinDepositWei) >= 0 {
		r, err := s.referrals.GetUnpaidByReferee(ctx, d.TelegramID)
		if err != nil {
			return err
		}
		referral = r
	}

	res, err := s.settlements.SettleDeposit(ctx, repositories.SettleInput{
		Deposit:         d,
		AmountWei:       d.AmountWei,
		CreditToBalance: creditToBalance,
		Referral:        referral,
		Now:             time.Now(),
	})
	if err != nil {
		return err
	}
	if !res.Credited {
		return nil
	}
	s.metrics.DepositsCredited.Inc()
	s.metrics.LedgerCredits.Inc()

	var balance *big.Int
	if creditToBalance {
		if balance, err = s.ledger.Balance(ctx, d.TelegramID); err != nil {
			s.logger.Warn("Read balance after settle failed", zap.Error(err))
		}
	}

	if res.InvoicePaid && invoice != nil {
		s.metrics.InvoicesPaid.Inc()
		if s.notifier != nil {
			if err := s.notifier.InvoicePaid(ctx, invoice); err != nil {
				s.logger.Warn("Invoice paid notification failed", zap.Error(err))
			}
		}
	}

	if s.notifier != nil {
		if err := s.notifier.DepositConfirmed(ctx, d, invoice, balance); err != nil {
			s.logger.Warn("Deposit confirmed notification failed", zap.Error(err))
		}
	}

	s.logger.Info("Deposit settled",
		zap.String("tx", d.TxHash),
		zap.Int64("telegram_id", d.TelegramID),
		zap.String("amount", money.FormatFull(d.AmountWei)),
		zap.Bool("invoice", !creditToBalance),
		zap.Bool("referral_credited", res.ReferralCredited))
	return nil
}

// ExpireInvoices marks overdue pending invoices expired and fires notifications.
func (s *PaymentService) ExpireInvoices(ctx context.Context) error {
	expired, err := s.invoices.ExpireDue(ctx, time.Now(), 100)
	if err != nil {
		return err
	}
	for _, inv := range expired {
		s.metrics.InvoiceExpired.Inc()
		if s.events != nil {
			s.events.PublishInvoice(ctx, models.WebhookEventInvoiceExpired, inv)
		}
		if s.notifier != nil {
			if err := s.notifier.InvoicePaid(ctx, inv); err != nil {
				s.logger.Warn("Invoice expired notification failed", zap.Error(err))
			}
		}
	}
	return nil
}

// ListUserDeposits returns a user's recent deposits for the bot UI.
func (s *PaymentService) ListUserDeposits(ctx context.Context, telegramID int64, limit int) ([]*models.Deposit, error) {
	return s.deposits.ListByTelegramID(ctx, telegramID, limit)
}

// GetDepositStats returns the credited deposit total and count.
func (s *PaymentService) GetDepositStats(ctx context.Context) (*big.Int, int64, error) {
	total, err := s.settlements.TotalCreditedDepositsWei(ctx)
	if err != nil {
		return nil, 0, err
	}
	n, err := s.settlements.CountCreditedDeposits(ctx)
	if err != nil {
		return nil, 0, err
	}
	return total, n, nil
}
