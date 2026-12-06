package config

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/money"

	"github.com/ethereum/go-ethereum/common"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/joho/godotenv"
	"github.com/spf13/viper"
)

type Config struct {
	App       AppConfig
	Telegram  TelegramConfig
	Postgres  PostgresConfig
	BSC       BSCConfig
	Create2   Create2Config
	Sweep     SweepConfig
	Referral  ReferralConfig
	API       APIConfig
	Webhook   WebhookConfig
	Reconcile ReconcileConfig
}

type AppConfig struct {
	Env      string
	LogLevel string
}

type TelegramConfig struct {
	BotToken        string
	AdminIDs        []int64
	OfficialChannel string
	LogChannelID    int64
}

type PostgresConfig struct {
	DatabaseURL string
}

type BSCConfig struct {
	NodeWSSURL    string
	NodeHTTPURL   string
	USDTContract  string
	ChainID       int64
	Confirmations int
	StartBlock    uint64
	BatchSize     uint64
	PollInterval  time.Duration
	MinDepositWei *big.Int
}

type Create2Config struct {
	FactoryAddress    string
	InitCodeHash      string
	CollectorAddress  string
	OperatorAddress   string
	OperatorPrivKey   string
	DerivationVersion string
}

type SweepConfig struct {
	Enabled       bool
	Schedule      string
	MinBalanceWei *big.Int
}

type ReferralConfig struct {
	RewardWei         *big.Int
	VestMinDepositWei *big.Int
}

type APIConfig struct {
	ListenAddr    string
	PublicBaseURL string
	InvoiceTTL    time.Duration
	BootstrapKey  string
}

type WebhookConfig struct {
	Timeout     time.Duration
	MaxAttempts int
}

type ReconcileConfig struct {
	Interval     time.Duration
	ToleranceWei *big.Int
}

func Load() (*Config, error) {
	_ = godotenv.Load()
	viper.AutomaticEnv()

	viper.SetDefault("APP_ENV", "development")
	viper.SetDefault("APP_LOG_LEVEL", "info")
	viper.SetDefault("BSC_CHAIN_ID", 56)
	viper.SetDefault("BSC_CONFIRMATIONS", 15)
	viper.SetDefault("BSC_START_BLOCK", 0)
	viper.SetDefault("BSC_BATCH_SIZE", 200)
	viper.SetDefault("BSC_POLL_INTERVAL", "3s")
	viper.SetDefault("BSC_MIN_DEPOSIT", "0.01")
	viper.SetDefault("CREATE2_DERIVATION_VERSION", "create2-v1")
	viper.SetDefault("SWEEP_ENABLED", true)
	viper.SetDefault("SWEEP_SCHEDULE", "0 0 * * *")
	viper.SetDefault("SWEEP_MIN_BALANCE", "1.0")
	viper.SetDefault("REFERRAL_REWARD_AMOUNT", "1.0")
	viper.SetDefault("REFERRAL_VEST_MIN_DEPOSIT", "1.0")
	viper.SetDefault("API_LISTEN_ADDR", ":8080")
	viper.SetDefault("API_INVOICE_TTL", "30m")
	viper.SetDefault("WEBHOOK_TIMEOUT", "10s")
	viper.SetDefault("WEBHOOK_MAX_ATTEMPTS", 8)
	viper.SetDefault("RECONCILE_INTERVAL", "15m")
	viper.SetDefault("RECONCILE_TOLERANCE", "0")

	minDeposit, err := money.Parse(viper.GetString("BSC_MIN_DEPOSIT"))
	if err != nil {
		return nil, fmt.Errorf("BSC_MIN_DEPOSIT: %w", err)
	}
	sweepMin, err := money.Parse(viper.GetString("SWEEP_MIN_BALANCE"))
	if err != nil {
		return nil, fmt.Errorf("SWEEP_MIN_BALANCE: %w", err)
	}
	referralReward, err := money.Parse(viper.GetString("REFERRAL_REWARD_AMOUNT"))
	if err != nil {
		return nil, fmt.Errorf("REFERRAL_REWARD_AMOUNT: %w", err)
	}
	vestMin, err := money.Parse(viper.GetString("REFERRAL_VEST_MIN_DEPOSIT"))
	if err != nil {
		return nil, fmt.Errorf("REFERRAL_VEST_MIN_DEPOSIT: %w", err)
	}
	tolerance, err := money.Parse(viper.GetString("RECONCILE_TOLERANCE"))
	if err != nil {
		return nil, fmt.Errorf("RECONCILE_TOLERANCE: %w", err)
	}
	invoiceTTL, err := time.ParseDuration(viper.GetString("API_INVOICE_TTL"))
	if err != nil {
		return nil, fmt.Errorf("API_INVOICE_TTL: %w", err)
	}
	webhookTimeout, err := time.ParseDuration(viper.GetString("WEBHOOK_TIMEOUT"))
	if err != nil {
		return nil, fmt.Errorf("WEBHOOK_TIMEOUT: %w", err)
	}
	reconcileInterval, err := time.ParseDuration(viper.GetString("RECONCILE_INTERVAL"))
	if err != nil {
		return nil, fmt.Errorf("RECONCILE_INTERVAL: %w", err)
	}
	pollInterval, err := time.ParseDuration(viper.GetString("BSC_POLL_INTERVAL"))
	if err != nil {
		return nil, fmt.Errorf("BSC_POLL_INTERVAL: %w", err)
	}

	cfg := &Config{
		App: AppConfig{Env: viper.GetString("APP_ENV"), LogLevel: viper.GetString("APP_LOG_LEVEL")},
		Telegram: TelegramConfig{
			BotToken:        viper.GetString("TELEGRAM_BOT_TOKEN"),
			AdminIDs:        parseAdminIDs(viper.GetString("TELEGRAM_ADMIN_IDS")),
			OfficialChannel: viper.GetString("TELEGRAM_OFFICIAL_CHANNEL"),
			LogChannelID:    viper.GetInt64("TELEGRAM_LOG_CHANNEL_ID"),
		},
		Postgres: PostgresConfig{DatabaseURL: viper.GetString("DATABASE_URL")},
		BSC: BSCConfig{
			NodeWSSURL:    viper.GetString("BSC_NODE_WSS_URL"),
			NodeHTTPURL:   viper.GetString("BSC_NODE_HTTP_URL"),
			USDTContract:  viper.GetString("BSC_USDT_CONTRACT"),
			ChainID:       viper.GetInt64("BSC_CHAIN_ID"),
			Confirmations: viper.GetInt("BSC_CONFIRMATIONS"),
			StartBlock:    viper.GetUint64("BSC_START_BLOCK"),
			BatchSize:     viper.GetUint64("BSC_BATCH_SIZE"),
			PollInterval:  pollInterval,
			MinDepositWei: minDeposit,
		},
		Create2: Create2Config{
			FactoryAddress:    viper.GetString("CREATE2_FACTORY_ADDRESS"),
			InitCodeHash:      viper.GetString("CREATE2_INIT_CODE_HASH"),
			CollectorAddress:  viper.GetString("CREATE2_COLLECTOR_ADDRESS"),
			OperatorAddress:   viper.GetString("CREATE2_OPERATOR_ADDRESS"),
			OperatorPrivKey:   viper.GetString("CREATE2_OPERATOR_PRIVATE_KEY"),
			DerivationVersion: viper.GetString("CREATE2_DERIVATION_VERSION"),
		},
		Sweep: SweepConfig{
			Enabled:       viper.GetBool("SWEEP_ENABLED"),
			Schedule:      viper.GetString("SWEEP_SCHEDULE"),
			MinBalanceWei: sweepMin,
		},
		Referral: ReferralConfig{RewardWei: referralReward, VestMinDepositWei: vestMin},
		API: APIConfig{
			ListenAddr:    viper.GetString("API_LISTEN_ADDR"),
			PublicBaseURL: viper.GetString("API_PUBLIC_BASE_URL"),
			InvoiceTTL:    invoiceTTL,
			BootstrapKey:  viper.GetString("API_BOOTSTRAP_KEY"),
		},
		Webhook: WebhookConfig{
			Timeout:     webhookTimeout,
			MaxAttempts: viper.GetInt("WEBHOOK_MAX_ATTEMPTS"),
		},
		Reconcile: ReconcileConfig{Interval: reconcileInterval, ToleranceWei: tolerance},
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	required := map[string]string{
		"DATABASE_URL":                 c.Postgres.DatabaseURL,
		"BSC_NODE_HTTP_URL":            c.BSC.NodeHTTPURL,
		"BSC_USDT_CONTRACT":            c.BSC.USDTContract,
		"CREATE2_FACTORY_ADDRESS":      c.Create2.FactoryAddress,
		"CREATE2_INIT_CODE_HASH":       c.Create2.InitCodeHash,
		"CREATE2_COLLECTOR_ADDRESS":    c.Create2.CollectorAddress,
		"CREATE2_OPERATOR_ADDRESS":     c.Create2.OperatorAddress,
		"CREATE2_OPERATOR_PRIVATE_KEY": c.Create2.OperatorPrivKey,
		"CREATE2_DERIVATION_VERSION":   c.Create2.DerivationVersion,
	}

	missing := make([]string, 0)
	for key, value := range required {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, key)
		}
	}
	// Telegram is optional: the HTTP API and the chain ingest are independent
	// of it. When a token is present the admin list must be well formed.
	if c.Telegram.BotToken != "" && len(c.Telegram.AdminIDs) == 0 {
		missing = append(missing, "TELEGRAM_ADMIN_IDS")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required configuration: %s", strings.Join(missing, ", "))
	}

	invalid := make([]string, 0)
	if !common.IsHexAddress(c.Create2.FactoryAddress) {
		invalid = append(invalid, "CREATE2_FACTORY_ADDRESS")
	}
	if !common.IsHexAddress(c.Create2.CollectorAddress) {
		invalid = append(invalid, "CREATE2_COLLECTOR_ADDRESS")
	}
	if !common.IsHexAddress(c.Create2.OperatorAddress) {
		invalid = append(invalid, "CREATE2_OPERATOR_ADDRESS")
	}
	if !common.IsHexAddress(c.BSC.USDTContract) {
		invalid = append(invalid, "BSC_USDT_CONTRACT")
	}
	if !isHexHash(c.Create2.InitCodeHash) {
		invalid = append(invalid, "CREATE2_INIT_CODE_HASH")
	}
	if len(invalid) > 0 {
		return fmt.Errorf("invalid configuration: %s", strings.Join(invalid, ", "))
	}

	operatorKey, err := ethcrypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(c.Create2.OperatorPrivKey), "0x"))
	if err != nil {
		return fmt.Errorf("invalid CREATE2_OPERATOR_PRIVATE_KEY: %w", err)
	}
	derivedOperator := ethcrypto.PubkeyToAddress(operatorKey.PublicKey)
	configuredOperator := common.HexToAddress(c.Create2.OperatorAddress)
	if derivedOperator != configuredOperator {
		return fmt.Errorf("CREATE2_OPERATOR_PRIVATE_KEY derives %s, but CREATE2_OPERATOR_ADDRESS is %s", derivedOperator.Hex(), configuredOperator.Hex())
	}

	if c.BSC.Confirmations < 1 {
		return errors.New("BSC_CONFIRMATIONS must be at least 1")
	}
	if c.Webhook.MaxAttempts < 1 {
		return errors.New("WEBHOOK_MAX_ATTEMPTS must be at least 1")
	}
	if c.Referral.VestMinDepositWei.Sign() < 0 {
		return errors.New("REFERRAL_VEST_MIN_DEPOSIT must not be negative")
	}
	return nil
}

func isHexHash(value string) bool {
	value = strings.TrimSpace(value)
	return len(value) == 66 && strings.HasPrefix(value, "0x") && common.FromHex(value) != nil
}

func parseAdminIDs(s string) []int64 {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if id, err := strconv.ParseInt(p, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *Config) IsAdmin(telegramID int64) bool {
	return slices.Contains(c.Telegram.AdminIDs, telegramID)
}
