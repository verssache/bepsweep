package config

import (
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestLoadRequiresDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	setRequiredEnv(t)

	cfg, err := Load()
	if err == nil {
		t.Fatalf("expected missing DATABASE_URL error, got cfg %#v", cfg)
	}
	if !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("expected error to mention DATABASE_URL, got %q", err.Error())
	}
}

func TestLoadAcceptsRequiredPostgresConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/app?sslmode=disable")
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected config to load, got %v", err)
	}
	if cfg.Postgres.DatabaseURL != "postgres://user:pass@localhost:5432/app?sslmode=disable" {
		t.Fatalf("unexpected database URL %q", cfg.Postgres.DatabaseURL)
	}
}

func TestLoadRequiresCreate2Config(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CREATE2_FACTORY_ADDRESS", "")

	cfg, err := Load()
	if err == nil {
		t.Fatalf("expected missing CREATE2_FACTORY_ADDRESS error, got cfg %#v", cfg)
	}
	if !strings.Contains(err.Error(), "CREATE2_FACTORY_ADDRESS") {
		t.Fatalf("expected error to mention CREATE2_FACTORY_ADDRESS, got %q", err.Error())
	}
}

func TestLoadAcceptsCreate2Config(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/app?sslmode=disable")
	setRequiredEnv(t)
	setCreate2Env(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected config to load, got %v", err)
	}
	if cfg.Create2.DerivationVersion != "create2-v1" {
		t.Fatalf("unexpected derivation version %q", cfg.Create2.DerivationVersion)
	}
}

func TestLoadRejectsOperatorPrivateKeyMismatch(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/app?sslmode=disable")
	setRequiredEnv(t)
	t.Setenv("CREATE2_OPERATOR_ADDRESS", "0x0000000000000000000000000000000000000002")

	cfg, err := Load()
	if err == nil {
		t.Fatalf("expected operator key mismatch error, got cfg %#v", cfg)
	}
	if !strings.Contains(err.Error(), "CREATE2_OPERATOR_PRIVATE_KEY derives") {
		t.Fatalf("expected operator mismatch error, got %q", err.Error())
	}
}

func setRequiredEnv(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)

	envs := map[string]string{
		"TELEGRAM_BOT_TOKEN":           "token",
		"TELEGRAM_ADMIN_IDS":           "123",
		"BSC_NODE_WSS_URL":             "wss://example.com",
		"BSC_NODE_HTTP_URL":            "https://example.com",
		"BSC_USDT_CONTRACT":            "0x55d398326f99059fF775485246999027B3197955",
		"TELEGRAM_LOG_CHANNEL_ID":      "-100123",
		"TELEGRAM_OFFICIAL_CHANNEL":    "@channel",
		"CREATE2_FACTORY_ADDRESS":      "0x1234567890abcdef1234567890abcdef12345678",
		"CREATE2_INIT_CODE_HASH":       "0x1111111111111111111111111111111111111111111111111111111111111111",
		"CREATE2_COLLECTOR_ADDRESS":    "0x0000000000000000000000000000000000000001",
		"CREATE2_OPERATOR_ADDRESS":     "0x8fd379246834eac74B8419FfdA202CF8051F7A03",
		"CREATE2_OPERATOR_PRIVATE_KEY": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}

	for key, value := range envs {
		t.Setenv(key, value)
	}
}

func setCreate2Env(t *testing.T) {
	t.Helper()
	envs := map[string]string{
		"CREATE2_FACTORY_ADDRESS":      "0x1234567890abcdef1234567890abcdef12345678",
		"CREATE2_INIT_CODE_HASH":       "0x1111111111111111111111111111111111111111111111111111111111111111",
		"CREATE2_COLLECTOR_ADDRESS":    "0x0000000000000000000000000000000000000001",
		"CREATE2_OPERATOR_ADDRESS":     "0x8fd379246834eac74B8419FfdA202CF8051F7A03",
		"CREATE2_OPERATOR_PRIVATE_KEY": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"CREATE2_DERIVATION_VERSION":   "create2-v1",
	}

	for key, value := range envs {
		t.Setenv(key, value)
	}
}
