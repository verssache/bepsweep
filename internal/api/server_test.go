package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/verssache/bepsweep/internal/api"
	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/database"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/dbtest"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"
	"github.com/verssache/bepsweep/internal/services"

	"go.uber.org/zap"
)

func newTestServer(t *testing.T) (*api.Server, *database.Postgres) {
	t.Helper()
	db := dbtest.Open(t)

	cfg := &config.Config{}
	cfg.API.InvoiceTTL = 30 * 60 * 1e9
	cfg.API.BootstrapKey = "bootstrap-test"
	cfg.BSC.ChainID = 56
	cfg.Create2.DerivationVersion = "create2-v1"
	cfg.Create2.FactoryAddress = "0x1234567890abcdef1234567890abcdef12345678"
	cfg.Create2.InitCodeHash = "0x1111111111111111111111111111111111111111111111111111111111111111"

	userRepo := repositories.NewUserRepository(db.Pool())
	systemRepo := repositories.NewSystemRepository(db.Pool())
	invoiceRepo := repositories.NewInvoiceRepository(db.Pool())
	walletRepo := repositories.NewWalletRepository(db.Pool())
	ledgerRepo := repositories.NewLedgerRepository(db.Pool())
	settlementRepo := repositories.NewSettlementRepository(db.Pool())
	apiKeyRepo := repositories.NewAPIKeyRepository(db.Pool())
	webhookRepo := repositories.NewWebhookRepository(db.Pool())

	walletService := services.NewWalletService(walletRepo, systemRepo, services.NewCreate2AddressProvider(cfg.Create2, cfg.BSC.ChainID), zap.NewNop())
	invoiceService := services.NewInvoiceService(invoiceRepo, walletService, settlementRepo, userRepo, ledgerRepo, cfg, zap.NewNop())
	apiKeys := services.NewAPIKeyService(apiKeyRepo, zap.NewNop())

	server := api.New(api.Deps{
		Cfg:          cfg,
		Invoices:     invoiceService,
		APIKeys:      apiKeys,
		WebhookStore: services.NewWebhookStore(webhookRepo),
		Metrics:      observability.NewMetrics(),
		Logger:       zap.NewNop(),
	})
	return server, db
}

func TestHealthzAndMetricsArePublic(t *testing.T) {
	server, _ := newTestServer(t)
	for _, path := range []string{"/healthz", "/metrics"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
	}
}

func TestInvoicesRequireAuth(t *testing.T) {
	server, _ := newTestServer(t)
	body := bytes.NewBufferString(`{"amount":"5"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/invoices", body)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestCreateAndFetchInvoiceOverHTTP(t *testing.T) {
	server, db := newTestServer(t)

	// Issue a real API key the way an operator would.
	apiKeySvc := services.NewAPIKeyService(repositories.NewAPIKeyRepository(db.Pool()), zap.NewNop())
	key, _, err := apiKeySvc.Issue(context.Background(), "merchant")
	if err != nil {
		t.Fatal(err)
	}

	create := bytes.NewBufferString(`{"amount":"12.5","external_id":"order-77","description":"Pro plan"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/invoices", create)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}

	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["amount_wei"] != money.MustParse("12.5").String() {
		t.Fatalf("amount_wei = %v", created["amount_wei"])
	}
	if created["status"] != "pending" {
		t.Fatalf("status = %v", created["status"])
	}
	address, _ := created["payment_address"].(string)
	if len(address) != 42 {
		t.Fatalf("payment address = %q", address)
	}

	id := int64(created["id"].(float64))
	get := httptest.NewRequest(http.MethodGet, "/v1/invoices/"+itoa(id), nil)
	get.Header.Set("Authorization", "Bearer "+key)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, get)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d", rec.Code)
	}

	// Contract amount is returned with 2 decimals, never float-derived.
	if created["amount"] != "12.50" {
		t.Fatalf("amount = %v, want 12.50", created["amount"])
	}

	// Duplicate external id must conflict, not silently create a second invoice.
	req = httptest.NewRequest(http.MethodPost, "/v1/invoices", bytes.NewBufferString(`{"amount":"12.5","external_id":"order-77"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d, want 409", rec.Code)
	}
}

func itoa(v int64) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}
