package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/verssache/bepsweep/internal/api"
	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/crypto"
	"github.com/verssache/bepsweep/internal/database"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/ingest"
	"github.com/verssache/bepsweep/internal/observability"
	"github.com/verssache/bepsweep/internal/services"
	"github.com/verssache/bepsweep/internal/telegram"
	"github.com/verssache/bepsweep/internal/telegram/handlers"
	"github.com/verssache/bepsweep/internal/telegram/keyboards"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := initLogger(cfg.App.LogLevel)
	defer logger.Sync()

	logger.Info("Starting bepsweep", zap.String("env", cfg.App.Env))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The bot is created after the services so it can be injected as the
	// notifier; notifications are wired right after construction.

	startupCtx, startupCancel := context.WithTimeout(ctx, 30*time.Second)
	defer startupCancel()

	postgres, err := database.NewPostgres(startupCtx, cfg.Postgres.DatabaseURL, logger)
	if err != nil {
		return fmt.Errorf("connect postgres: %w", err)
	}
	defer postgres.Close()

	rpc, err := chain.Dial(startupCtx, cfg.BSC.NodeHTTPURL)
	if err != nil {
		return fmt.Errorf("connect rpc: %w", err)
	}
	defer rpc.Close()

	chainID, err := rpc.ChainID(startupCtx)
	if err != nil {
		return fmt.Errorf("read chain id: %w", err)
	}
	if chainID.Int64() != cfg.BSC.ChainID {
		return fmt.Errorf("BSC_CHAIN_ID=%d but node reports %d", cfg.BSC.ChainID, chainID.Int64())
	}

	metrics := observability.NewMetrics()

	// Repositories
	userRepo := repositories.NewUserRepository(postgres.Pool())
	walletRepo := repositories.NewWalletRepository(postgres.Pool())
	txRepo := repositories.NewTransferRepository(postgres.Pool())
	depositRepo := repositories.NewDepositRepository(postgres.Pool())
	cursorRepo := repositories.NewCursorRepository(postgres.Pool())
	invoiceRepo := repositories.NewInvoiceRepository(postgres.Pool())
	ledgerRepo := repositories.NewLedgerRepository(postgres.Pool())
	settlementRepo := repositories.NewSettlementRepository(postgres.Pool())
	referralRepo := repositories.NewReferralRepository(postgres.Pool())
	systemRepo := repositories.NewSystemRepository(postgres.Pool())
	sweepRepo := repositories.NewSweepRepository(postgres.Pool())
	apiKeyRepo := repositories.NewAPIKeyRepository(postgres.Pool())
	webhookRepo := repositories.NewWebhookRepository(postgres.Pool())
	reconRepo := repositories.NewReconciliationRepository(postgres.Pool())

	// Verify the configured init code hash matches the deployed factory's token
	// and collector. A mismatch would route deposits to addresses the factory
	// never deploys, so refuse to start.
	token := common.HexToAddress(cfg.BSC.USDTContract)
	if err := verifyInitCodeHash(cfg, token); err != nil {
		return err
	}

	// Services
	userService := services.NewUserService(userRepo, systemRepo, logger)
	walletProvider := services.NewCreate2AddressProvider(cfg.Create2, cfg.BSC.ChainID)
	walletService := services.NewWalletService(walletRepo, systemRepo, walletProvider, logger)
	referralService := services.NewReferralService(referralRepo, userRepo, cfg, logger)
	paymentService := services.NewPaymentService(
		txRepo, depositRepo, settlementRepo, walletRepo, invoiceRepo, ledgerRepo, referralRepo, cfg, metrics, logger)
	invoiceService := services.NewInvoiceService(invoiceRepo, walletService, settlementRepo, userRepo, ledgerRepo, cfg, logger)
	apiKeyService := services.NewAPIKeyService(apiKeyRepo, logger)
	webhookStore := services.NewWebhookStore(webhookRepo)
	events := services.NewEventPublisher(webhookRepo, logger)
	invoiceService.SetEventPublisher(events)
	paymentService.SetEventPublisher(events)

	sweepService, err := services.NewSweepService(walletRepo, sweepRepo, systemRepo, cfg, rpc, metrics, logger)
	if err != nil {
		return fmt.Errorf("sweep service: %w", err)
	}
	reconService := services.NewReconciliationService(cfg, rpc, ledgerRepo, userRepo, walletRepo, reconRepo, metrics, logger)
	confirmer := services.NewConfirmer(cfg, rpc, paymentService, metrics, logger)
	dispatcher := services.NewWebhookDispatcher(webhookRepo, &cfg.Webhook, metrics, logger)

	// Ingest: websocket (latency) + durable cursor loop (truth)
	headListener := ingest.NewHeadListener(cfg.BSC.NodeWSSURL, metrics, logger)
	scanner := ingest.NewScanner(ingest.Config{
		ChainID:       cfg.BSC.ChainID,
		Token:         token,
		TransferTopic: common.HexToHash(crypto.TransferEventSignature),
		Confirmations: cfg.BSC.Confirmations,
		BatchSize:     cfg.BSC.BatchSize,
		PollInterval:  cfg.BSC.PollInterval,
		StartBlock:    cfg.BSC.StartBlock,
	}, rpc, cursorRepo, txRepo, paymentService.IngestTransfers, headListener, metrics, logger)

	// Telegram is optional: when no token is configured the HTTP API and the
	// chain ingest run headless.
	var chatGateway *telegram.Gateway
	if cfg.Telegram.BotToken != "" {
		kbs := keyboards.NewKeyboards()
		h := handlers.NewHandlers(
			userService, walletService, referralService, paymentService, sweepService,
			invoiceService, apiKeyService, ledgerRepo, reconService, cfg, logger, kbs)
		chatGateway, err = telegram.New(cfg, h, logger)
		if err != nil {
			return fmt.Errorf("telegram bot: %w", err)
		}
		notif := services.NewTelegramNotifier(chatGateway.API(), cfg, logger)
		paymentService.SetNotifier(notif)
		invoiceService.SetNotifier(notif)
		reconService.SetNotifier(notif)
	} else {
		logger.Info("Telegram disabled (no TELEGRAM_BOT_TOKEN); running headless")
	}

	// HTTP API
	apiServer := api.New(api.Deps{
		Cfg:          cfg,
		Invoices:     invoiceService,
		APIKeys:      apiKeyService,
		WebhookStore: webhookStore,
		Metrics:      metrics,
		Health:       newHealthSource(scanner),
		Logger:       logger,
	})

	var wg sync.WaitGroup
	background := func(name string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("Background service stopped", zap.String("service", name), zap.Error(err))
			}
		}()
	}

	background("head-listener", func(ctx context.Context) error { headListener.Run(ctx); return nil })
	background("scanner", scanner.Run)
	background("confirmer", func(ctx context.Context) error { confirmer.Run(ctx); return nil })
	background("webhook-dispatcher", func(ctx context.Context) error { dispatcher.Run(ctx); return nil })
	background("reconciler", func(ctx context.Context) error { reconService.Run(ctx); return nil })
	background("api", apiServer.Serve)
	if chatGateway != nil {
		background("telegram", chatGateway.Run)
	}

	if err := sweepService.Start(ctx); err != nil {
		logger.Error("Sweep scheduler failed to start", zap.Error(err))
	}
	defer sweepService.Stop()

	// First liability snapshot at boot, once the cursor is live.
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			if _, err := reconService.Reconcile(ctx); err != nil {
				logger.Warn("Startup reconciliation reported a problem", zap.Error(err))
			}
		}
	}()

	logger.Info("bepsweep is running",
		zap.String("api", cfg.API.ListenAddr),
		zap.Int("confirmations", cfg.BSC.Confirmations))

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan
	logger.Info("Shutting down…")
	cancel()
	wg.Wait()
	logger.Info("Shutdown complete")
	return nil
}

// verifyInitCodeHash recomputes keccak256(Forwarder creationCode + args) from the
// compiled artifact and compares it with CREATE2_INIT_CODE_HASH.
func verifyInitCodeHash(cfg *config.Config, token common.Address) error {
	artifact, err := os.ReadFile("contracts/artifacts/Forwarder.bin")
	if err != nil {
		// Artifact is optional at runtime: operators may deploy from elsewhere.
		return nil
	}
	hash, err := crypto.ComputeForwarderInitCodeHash(string(artifact), token, common.HexToAddress(cfg.Create2.CollectorAddress))
	if err != nil {
		return fmt.Errorf("compute init code hash: %w", err)
	}
	if hash.Hex() != common.HexToHash(cfg.Create2.InitCodeHash).Hex() {
		return fmt.Errorf("CREATE2_INIT_CODE_HASH mismatch: env %s, local Forwarder artifact %s (recompile or fix env before accepting deposits)",
			cfg.Create2.InitCodeHash, hash.Hex())
	}
	return nil
}

func initLogger(level string) *zap.Logger {
	var zapLevel zapcore.Level
	switch level {
	case "debug":
		zapLevel = zapcore.DebugLevel
	case "warn":
		zapLevel = zapcore.WarnLevel
	case "error":
		zapLevel = zapcore.ErrorLevel
	default:
		zapLevel = zapcore.InfoLevel
	}
	cfg := zap.Config{
		Level:            zap.NewAtomicLevelAt(zapLevel),
		Development:      false,
		Encoding:         "console",
		EncoderConfig:    zap.NewDevelopmentEncoderConfig(),
		OutputPaths:      []string{"stdout"},
		ErrorOutputPaths: []string{"stderr"},
	}
	logger, err := cfg.Build()
	if err != nil {
		panic("failed to initialize logger: " + err.Error())
	}
	return logger
}
