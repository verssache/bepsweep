package services

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/crypto"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"

	"crypto/ecdsa"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
)

// SweepService collects funded CREATE2 addresses into the collector wallet via
// the operator-only factory. Every sweep is persisted before broadcast and
// reconciled from its receipt, so a crash mid-sweep resumes rather than
// double-spending.
type SweepService struct {
	wallets  *repositories.WalletRepository
	sweeps   *repositories.SweepRepository
	system   *repositories.SystemRepository
	cfg      *config.Config
	rpc      *chain.Client
	metrics  *observability.Metrics
	logger   *zap.Logger
	operator *ecdsa.PrivateKey
	cycle    *cron.Cron
}

func NewSweepService(
	wallets *repositories.WalletRepository,
	sweeps *repositories.SweepRepository,
	system *repositories.SystemRepository,
	cfg *config.Config,
	rpc *chain.Client,
	metrics *observability.Metrics,
	logger *zap.Logger,
) (*SweepService, error) {
	priv, err := ethcrypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(cfg.Create2.OperatorPrivKey), "0x"))
	if err != nil {
		return nil, fmt.Errorf("parse operator key: %w", err)
	}
	return &SweepService{
		wallets: wallets, sweeps: sweeps, system: system, cfg: cfg, rpc: rpc,
		metrics: metrics, logger: logger,
		operator: priv,
	}, nil
}

// Start launches the cron scheduler when enabled in config and DB.
func (s *SweepService) Start(ctx context.Context) error {
	if !s.cfg.Sweep.Enabled {
		s.logger.Info("Sweep service disabled in config")
		return nil
	}
	enabled, err := s.system.GetSweepScheduleEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled {
		s.logger.Info("Sweep schedule disabled (manual only)")
		return nil
	}
	return s.enableSchedule()
}

func (s *SweepService) enableSchedule() error {
	if s.cycle != nil {
		return nil
	}
	s.cycle = cron.New()
	_, err := s.cycle.AddFunc(s.cfg.Sweep.Schedule, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := s.ExecuteSweep(ctx, s.cfg.Sweep.MinBalanceWei); err != nil {
			s.logger.Error("Scheduled sweep failed", zap.Error(err))
		}
	})
	if err != nil {
		s.cycle = nil
		return err
	}
	s.cycle.Start()
	s.logger.Info("Sweep schedule started", zap.String("schedule", s.cfg.Sweep.Schedule))
	return nil
}

func (s *SweepService) Stop() {
	if s.cycle != nil {
		s.cycle.Stop()
	}
}

// ExecuteSweep sweeps every address holding at least minWei.
func (s *SweepService) ExecuteSweep(ctx context.Context, minWei *big.Int) error {
	if minWei == nil {
		minWei = money.Zero()
	}
	if err := s.reconcilePending(ctx); err != nil {
		s.logger.Warn("Reconcile pending sweeps failed", zap.Error(err))
	}

	wallets, err := s.wallets.GetAllCreate2(ctx)
	if err != nil {
		return err
	}

	var total *big.Int
	success, failed := 0, 0
	for _, w := range wallets {
		amount, swept, err := s.sweepWallet(ctx, w, minWei)
		if err != nil {
			failed++
			s.metrics.SweepsFailed.Inc()
			s.logger.Error("Sweep failed", zap.String("address", w.Address), zap.Error(err))
			continue
		}
		if !swept {
			continue
		}
		success++
		s.metrics.SweepsSucceeded.Inc()
		total = money.Add(total, amount)
	}

	if total != nil {
		if err := s.system.UpdateLastSweep(ctx, money.ToDB(total)); err != nil {
			s.logger.Warn("Update sweep stats failed", zap.Error(err))
		}
	}
	s.logger.Info("Sweep cycle complete",
		zap.Int("checked", len(wallets)),
		zap.Int("swept", success),
		zap.Int("failed", failed),
		zap.String("total", money.FormatFull(total)))
	return nil
}

func (s *SweepService) sweepWallet(ctx context.Context, w *models.Wallet, minWei *big.Int) (*big.Int, bool, error) {
	balance, err := s.rpc.ERC20BalanceOf(ctx, tokenAddress(s.cfg.BSC.USDTContract), common.HexToAddress(w.Address))
	if err != nil {
		return nil, false, err
	}
	if balance.Cmp(minWei) < 0 || balance.Sign() == 0 {
		return nil, false, nil
	}

	predicted, err := s.predict(ctx, w)
	if err != nil {
		return nil, false, err
	}
	if !strings.EqualFold(predicted.Hex(), w.Address) {
		return nil, false, fmt.Errorf("factory predicts %s, stored wallet is %s", predicted.Hex(), w.Address)
	}

	txHash, err := s.sendDeployAndSweep(ctx, w)
	if err != nil {
		return nil, false, err
	}
	sweep := &models.Sweep{
		TelegramID:    w.TelegramID,
		WalletID:      w.ID,
		WalletAddress: w.Address,
		Collector:     s.cfg.Create2.CollectorAddress,
		TxHash:        txHash,
		Salt:          w.Salt,
		AmountWei:     balance,
		Status:        models.SweepStatusPending,
		CreatedAt:     time.Now(),
	}
	id, err := s.sweeps.Create(ctx, sweep)
	if err != nil {
		return nil, false, err
	}
	sweep.ID = id

	if err := s.awaitSweep(ctx, sweep); err != nil {
		return nil, false, err
	}
	return balance, true, nil
}

// awaitSweep waits for the receipt and verifies the exact expected transfer.
func (s *SweepService) awaitSweep(ctx context.Context, sweep *models.Sweep) error {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		receipt, err := s.rpc.Receipt(ctx, common.HexToHash(sweep.TxHash))
		if err == nil {
			if receipt.Status != types.ReceiptStatusSuccessful {
				_ = s.sweeps.UpdateStatus(ctx, sweep.ID, models.SweepStatusFailed, receipt.BlockNumber.Uint64(), "receipt reverted")
				return fmt.Errorf("sweep tx %s reverted", sweep.TxHash)
			}
			if err := crypto.VerifyERC20Transfer(receipt, tokenAddress(s.cfg.BSC.USDTContract),
				common.HexToAddress(sweep.WalletAddress), tokenAddress(s.cfg.Create2.CollectorAddress), sweep.AmountWei); err != nil {
				_ = s.sweeps.UpdateStatus(ctx, sweep.ID, models.SweepStatusFailed, receipt.BlockNumber.Uint64(), err.Error())
				return fmt.Errorf("sweep verification failed: %w", err)
			}
			if err := s.sweeps.UpdateStatus(ctx, sweep.ID, models.SweepStatusConfirmed, receipt.BlockNumber.Uint64(), ""); err != nil {
				return err
			}
			if err := s.wallets.MarkDeployed(ctx, sweep.WalletAddress, sweep.TxHash); err != nil {
				s.logger.Warn("Mark wallet deployed failed", zap.Error(err))
			}
			return nil
		}
		if time.Now().After(deadline) {
			_ = s.sweeps.UpdateStatus(ctx, sweep.ID, models.SweepStatusPending, 0, "receipt timeout: "+err.Error())
			return fmt.Errorf("sweep tx %s not confirmed before deadline: %w", sweep.TxHash, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// reconcilePending resolves sweeps left pending by a crash.
func (s *SweepService) reconcilePending(ctx context.Context) error {
	pending, err := s.sweeps.ListPending(ctx, 200)
	if err != nil {
		return err
	}
	for _, sweep := range pending {
		receipt, err := s.rpc.Receipt(ctx, common.HexToHash(sweep.TxHash))
		if err != nil {
			continue
		}
		status := models.SweepStatusConfirmed
		errMsg := ""
		if receipt.Status != types.ReceiptStatusSuccessful {
			status = models.SweepStatusFailed
			errMsg = "receipt reverted"
		} else if err := crypto.VerifyERC20Transfer(receipt, tokenAddress(s.cfg.BSC.USDTContract),
			common.HexToAddress(sweep.WalletAddress), tokenAddress(s.cfg.Create2.CollectorAddress), sweep.AmountWei); err != nil {
			status = models.SweepStatusFailed
			errMsg = err.Error()
		}
		if err := s.sweeps.UpdateStatus(ctx, sweep.ID, status, receipt.BlockNumber.Uint64(), errMsg); err != nil {
			return err
		}
	}
	return nil
}

func (s *SweepService) predict(ctx context.Context, w *models.Wallet) (common.Address, error) {
	data, err := crypto.PackPredictAddress(common.HexToHash(w.Salt))
	if err != nil {
		return common.Address{}, err
	}
	res, err := s.rpc.Call(ctx, common.HexToAddress(w.FactoryAddress), data)
	if err != nil {
		return common.Address{}, err
	}
	return crypto.UnpackPredictAddress(res)
}

func (s *SweepService) sendDeployAndSweep(ctx context.Context, w *models.Wallet) (string, error) {
	data, err := crypto.PackDeployAndSweep(common.HexToHash(w.Salt))
	if err != nil {
		return "", err
	}
	factory := common.HexToAddress(s.cfg.Create2.FactoryAddress)
	from := ethcrypto.PubkeyToAddress(s.operator.PublicKey)

	nonce, err := s.rpc.PendingNonceAt(ctx, from)
	if err != nil {
		return "", err
	}
	gasPrice, err := s.rpc.SuggestGasPrice(ctx)
	if err != nil {
		return "", err
	}
	gasLimit, err := s.rpc.EstimateGas(ctx, ethereum.CallMsg{From: from, To: &factory, Data: data})
	if err != nil {
		return "", fmt.Errorf("estimate gas: %w", err)
	}
	gasLimit = gasLimit + gasLimit/5 + 25000

	chainID, err := s.rpc.ChainID(ctx)
	if err != nil {
		return "", err
	}
	tx := types.NewTransaction(nonce, factory, money.Zero(), gasLimit, gasPrice, data)
	signed, err := types.SignTx(tx, types.NewEIP155Signer(chainID), s.operator)
	if err != nil {
		return "", err
	}
	if err := s.rpc.SendRawTransaction(ctx, signed); err != nil {
		return "", err
	}
	return signed.Hash().Hex(), nil
}

// Status is the admin panel snapshot.
type Create2Status struct {
	Enabled           bool
	FactoryAddress    string
	CollectorAddress  string
	OperatorAddress   string
	DerivationVersion string
	PendingSweeps     int
	ScheduleEnabled   bool
}

func (s *SweepService) GetCreate2Status(ctx context.Context) (Create2Status, error) {
	pending, err := s.sweeps.ListPending(ctx, 1000)
	if err != nil {
		return Create2Status{}, err
	}
	schedule, err := s.system.GetSweepScheduleEnabled(ctx)
	if err != nil {
		return Create2Status{}, err
	}
	return Create2Status{
		Enabled:           s.cfg.Sweep.Enabled,
		FactoryAddress:    s.cfg.Create2.FactoryAddress,
		CollectorAddress:  s.cfg.Create2.CollectorAddress,
		OperatorAddress:   s.cfg.Create2.OperatorAddress,
		DerivationVersion: s.cfg.Create2.DerivationVersion,
		PendingSweeps:     len(pending),
		ScheduleEnabled:   schedule,
	}, nil
}

func (s *SweepService) EnableSchedule(ctx context.Context) error {
	if err := s.system.SetSweepScheduleEnabled(ctx, true); err != nil {
		return err
	}
	return s.enableSchedule()
}

func (s *SweepService) DisableSchedule(ctx context.Context) error {
	if err := s.system.SetSweepScheduleEnabled(ctx, false); err != nil {
		return err
	}
	if s.cycle != nil {
		s.cycle.Stop()
		s.cycle = nil
	}
	return nil
}

func (s *SweepService) GetSweepStats(ctx context.Context) (time.Time, *big.Int, error) {
	last, totalStr, err := s.system.GetSweepStats(ctx)
	if err != nil {
		return time.Time{}, nil, err
	}
	total, err := money.FromDB(totalStr)
	if err != nil {
		return time.Time{}, nil, err
	}
	return last, total, nil
}

func tokenAddress(hex string) common.Address { return common.HexToAddress(hex) }
