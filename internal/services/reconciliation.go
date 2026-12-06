package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
)

// ReconciliationService proves the books: user liabilities must be covered by
// on-chain assets (collector balance plus funds still sitting in deposit
// addresses). Any gap is a real accounting bug and is persisted + alerted.
type ReconciliationService struct {
	cfg      *config.Config
	rpc      *chain.Client
	ledger   *repositories.LedgerRepository
	wallets  *repositories.WalletRepository
	users    *repositories.UserRepository
	recon    *repositories.ReconciliationRepository
	metrics  *observability.Metrics
	logger   *zap.Logger
	notifier Notifier
	interval time.Duration
}

func NewReconciliationService(
	cfg *config.Config,
	rpc *chain.Client,
	ledger *repositories.LedgerRepository,
	users *repositories.UserRepository,
	wallets *repositories.WalletRepository,
	recon *repositories.ReconciliationRepository,
	metrics *observability.Metrics,
	logger *zap.Logger,
) *ReconciliationService {
	return &ReconciliationService{
		cfg: cfg, rpc: rpc, ledger: ledger, users: users, wallets: wallets, recon: recon,
		metrics: metrics, logger: logger, interval: cfg.Reconcile.Interval,
	}
}

func (r *ReconciliationService) SetNotifier(n Notifier) { r.notifier = n }

// Run blocks until ctx is cancelled, reconciling on a fixed interval.
func (r *ReconciliationService) Run(ctx context.Context) {
	if r.interval <= 0 {
		return
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := r.Reconcile(ctx); err != nil {
				r.logger.Error("Reconciliation failed", zap.Error(err))
			}
		}
	}
}

// Reconcile computes and stores one liability snapshot.
//
//	liability  = sum(user_liability ledger postings)
//	cacheDrift = sum(users.balance_wei) - liability      (must be 0)
//	unprocessed = token balance still held by deposit addresses
//	covered    = collector balance + unprocessed
//	gap        = liability - covered
func (r *ReconciliationService) Reconcile(ctx context.Context) (*models.ReconciliationRun, error) {
	liability, err := r.ledger.TotalLiabilityWei(ctx)
	if err != nil {
		return nil, fmt.Errorf("ledger liability: %w", err)
	}
	cached, err := r.users.SumBalancesWei(ctx)
	if err != nil {
		return nil, fmt.Errorf("cached balances: %w", err)
	}
	drift := money.Sub(cached, liability)
	if drift.Sign() != 0 {
		r.logger.Error("Balance cache drift from ledger",
			zap.String("cached", money.ToDB(cached)),
			zap.String("ledger", money.ToDB(liability)))
	}

	collectorBalance, err := r.rpc.ERC20BalanceOf(ctx, common.HexToAddress(r.cfg.BSC.USDTContract), common.HexToAddress(r.cfg.Create2.CollectorAddress))
	if err != nil {
		return nil, fmt.Errorf("collector balance: %w", err)
	}

	unprocessed, err := r.pendingDepositAddressBalance(ctx)
	if err != nil {
		return nil, err
	}

	covered := money.Add(collectorBalance, unprocessed)
	gap := money.Sub(liability, covered)
	healthy := gap.Sign() >= 0 && gap.Cmp(r.cfg.Reconcile.ToleranceWei) <= 0 && drift.Sign() == 0

	run := &models.ReconciliationRun{
		LiabilityWei:     liability,
		CollectorWei:     collectorBalance,
		UnprocessedWei:   unprocessed,
		DifferenceWei:    gap,
		CollectorAddress: strings.ToLower(r.cfg.Create2.CollectorAddress),
		Healthy:          healthy,
		CreatedAt:        time.Now(),
	}
	if _, err := r.recon.Save(ctx, run); err != nil {
		return nil, fmt.Errorf("save reconciliation: %w", err)
	}

	r.metrics.ReconcileRuns.Inc()
	r.metrics.LiabilityWei.Set(clampInt64(liability))
	r.metrics.CollectorWei.Set(clampInt64(collectorBalance))

	if !healthy {
		msg := fmt.Sprintf("Liability reconciliation unhealthy: liability=%s USDT covered=%s USDT gap=%s USDT drift=%s",
			money.FormatFull(liability), money.FormatFull(covered), money.FormatFull(gap), money.FormatFull(drift))
		r.logger.Error(msg)
		if r.notifier != nil {
			if err := r.notifier.Alert(ctx, msg); err != nil {
				r.logger.Warn("Reconciliation alert failed", zap.Error(err))
			}
		}
		return run, errors.New("reconciliation unhealthy")
	}

	r.logger.Info("Reconciliation healthy",
		zap.String("liability", money.FormatFull(liability)),
		zap.String("collector", money.FormatFull(collectorBalance)),
		zap.String("unprocessed", money.FormatFull(unprocessed)))
	return run, nil
}

// pendingDepositAddressBalance sums the token balance of deposit addresses that
// have not been swept yet. Only addresses with a recorded deposit are sampled,
// which bounds the RPC cost.
func (r *ReconciliationService) pendingDepositAddressBalance(ctx context.Context) (*big.Int, error) {
	addresses, err := r.wallets.UnsweptDepositAddresses(ctx, 2000)
	if err != nil {
		return nil, err
	}
	token := common.HexToAddress(r.cfg.BSC.USDTContract)
	total := money.Zero()
	for _, addr := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		bal, err := r.rpc.ERC20BalanceOf(ctx, token, common.HexToAddress(addr))
		if err != nil {
			return nil, err
		}
		total.Add(total, bal)
	}
	return total, nil
}

// clampInt64 clamps a base-unit amount into a Prometheus gauge. Values above
// int64 max saturate; exact totals live in reconciliation_runs, not metrics.
func clampInt64(v *big.Int) int64 {
	if v == nil || v.Sign() == 0 {
		return 0
	}
	max := big.NewInt(math.MaxInt64)
	if v.Cmp(max) > 0 {
		return math.MaxInt64
	}
	return v.Int64()
}
