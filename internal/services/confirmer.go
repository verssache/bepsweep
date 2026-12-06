package services

import (
	"context"
	"time"

	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/observability"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
)

// Confirmer periodically settles confirmed deposits and expires invoices.
// It verifies, per deposit, that the transaction receipt still exists and that
// the receipt's block hash matches the block we first observed. That single
// check defeats both reorg-credits and phantom credits from a bad RPC.
type Confirmer struct {
	cfg      *config.Config
	rpc      *chain.Client
	payments *PaymentService
	metrics  *observability.Metrics
	logger   *zap.Logger
	interval time.Duration
}

func NewConfirmer(cfg *config.Config, rpc *chain.Client, payments *PaymentService, metrics *observability.Metrics, logger *zap.Logger) *Confirmer {
	return &Confirmer{
		cfg: cfg, rpc: rpc, payments: payments, metrics: metrics, logger: logger,
		interval: 5 * time.Second,
	}
}

// Run blocks until ctx is cancelled.
func (c *Confirmer) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.Tick(ctx); err != nil {
				c.logger.Warn("Confirmer tick failed", zap.Error(err))
			}
		}
	}
}

// Tick performs one confirmation pass.
func (c *Confirmer) Tick(ctx context.Context) error {
	head, err := c.rpc.LatestBlock(ctx)
	if err != nil {
		return err
	}
	if err := c.payments.ConfirmDeposits(ctx, head, c.inspect); err != nil {
		return err
	}
	if err := c.payments.ExpireInvoices(ctx); err != nil {
		return err
	}
	return nil
}

// inspect answers "is this deposit still real on the canonical chain?".
func (c *Confirmer) inspect(ctx context.Context, d *models.Deposit) (canonical bool, receiptOK bool, reason string) {
	receipt, err := c.rpc.Receipt(ctx, common.HexToHash(d.TxHash))
	if err != nil {
		if chain.IsNotFound(err) {
			return false, false, "receipt not found"
		}
		return true, false, "receipt lookup error: " + err.Error()
	}
	if receipt.Status != 1 {
		// A reverted transaction cannot have produced a USDT transfer.
		return false, false, "receipt reverted"
	}
	if receipt.BlockHash.Hex() != d.BlockHash {
		return false, false, "receipt block hash moved"
	}

	// Confirm the block is still on the canonical chain.
	hdr, err := c.rpc.HeaderAt(ctx, d.BlockNumber)
	if err != nil {
		if chain.IsNotFound(err) {
			return true, false, "header not available yet"
		}
		return true, false, "header lookup error: " + err.Error()
	}
	if hdr.Hash.Hex() != d.BlockHash {
		return false, false, "block hash replaced"
	}
	if receipt.BlockNumber.Uint64() != d.BlockNumber {
		return false, false, "receipt block number mismatch"
	}
	return true, true, ""
}
