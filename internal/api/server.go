// Package api exposes the merchant-facing HTTP surface: invoice creation and
// lookup, webhook management, health and Prometheus metrics. It is intentionally
// small and dependency-free (net/http + encoding/json).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/money"
	"github.com/verssache/bepsweep/internal/observability"
	"github.com/verssache/bepsweep/internal/services"

	"go.uber.org/zap"
)

// HealthSource reports liveness for /healthz. Any JSON-marshalable value is
// accepted so the wiring can own the concrete status type.
type HealthSource interface {
	Health(ctx context.Context) any
}

// Health is the JSON body served by /healthz.
type Health struct {
	Status      string `json:"status"`
	ChainHead   uint64 `json:"chain_head"`
	IngestBlock uint64 `json:"ingest_block"`
	LagBlocks   uint64 `json:"lag_blocks"`
	WSConnected bool   `json:"ws_connected"`
	LastIngest  string `json:"last_ingest_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

// Deps are everything the server needs. All fields are required except Health.
type Deps struct {
	Cfg          *config.Config
	Invoices     *services.InvoiceService
	APIKeys      *services.APIKeyService
	Webhooks     *services.WebhookDispatcher
	WebhookStore *services.WebhookStore
	Metrics      *observability.Metrics
	Health       HealthSource
	Logger       *zap.Logger
}

// Server is the HTTP server wrapper.
type Server struct {
	deps Deps
	mux  *http.ServeMux
}

// New builds the router.
func New(deps Deps) *Server {
	s := &Server{deps: deps, mux: http.NewServeMux()}
	s.routes()
	return s
}

// Handler returns the root handler (useful in tests).
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)

	s.mux.Handle("POST /v1/invoices", s.auth(s.handleCreateInvoice))
	s.mux.Handle("GET /v1/invoices/{id}", s.auth(s.handleGetInvoice))
	s.mux.Handle("GET /v1/invoices/by-external-id/{externalID}", s.auth(s.handleGetInvoiceByExternal))

	s.mux.Handle("POST /v1/webhooks", s.auth(s.handleCreateWebhook))
	s.mux.Handle("GET /v1/webhooks", s.auth(s.handleListWebhooks))
	s.mux.Handle("DELETE /v1/webhooks/{id}", s.auth(s.handleDeleteWebhook))

	s.mux.Handle("POST /v1/api-keys", s.auth(s.handleCreateAPIKey))
	s.mux.Handle("GET /v1/api-keys", s.auth(s.handleListAPIKeys))
	s.mux.Handle("POST /v1/api-keys/{id}/revoke", s.auth(s.handleRevokeAPIKey))
}

// Serve runs the server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.deps.Cfg.API.ListenAddr,
		Handler:           s.mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	s.deps.Logger.Info("API server listening", zap.String("addr", s.deps.Cfg.API.ListenAddr))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ---- middleware ----

type ctxKey int

const apiKeyCtxKey ctxKey = 1

func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer"))
		if token == "" {
			token = r.Header.Get("X-Api-Key")
		}
		// Bootstrap key is for first-run automation only; it authenticates as
		// key id 0 and is never stored.
		if bootstrap := s.deps.Cfg.API.BootstrapKey; bootstrap != "" && token == bootstrap {
			next(w, r.WithContext(context.WithValue(r.Context(), apiKeyCtxKey, &models.APIKey{ID: 0, Name: "bootstrap"})))
			return
		}
		key, err := s.deps.APIKeys.Verify(r.Context(), token)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid api key")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), apiKeyCtxKey, key)))
	})
}

func apiKeyFrom(ctx context.Context) *models.APIKey {
	key, _ := ctx.Value(apiKeyCtxKey).(*models.APIKey)
	return key
}

// ---- handlers ----

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if s.deps.Health == nil {
		writeJSON(w, http.StatusOK, Health{Status: "ok"})
		return
	}
	body := s.deps.Health.Health(r.Context())
	status := http.StatusOK
	if h, ok := body.(Health); ok && h.Status != "ok" {
		status = http.StatusServiceUnavailable
	}
	if h, ok := body.(interface{ GetStatus() string }); ok && h.GetStatus() != "ok" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, body)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if s.deps.Metrics != nil {
		_ = s.deps.Metrics.Registry.WritePrometheus(w)
	}
}

type createInvoiceRequest struct {
	Amount      string `json:"amount"`
	AmountWei   string `json:"amount_wei"`
	ExternalID  string `json:"external_id"`
	Description string `json:"description"`
	TelegramID  int64  `json:"telegram_id"`
	TTLSeconds  int64  `json:"ttl_seconds"`
}

func (s *Server) handleCreateInvoice(w http.ResponseWriter, r *http.Request) {
	var req createInvoiceRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	amount, err := parseAmount(req.AmountWei, req.Amount)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_amount", err.Error())
		return
	}
	inv, err := s.deps.Invoices.CreateInvoice(r.Context(), services.CreateInvoiceInput{
		ExternalID:  strings.TrimSpace(req.ExternalID),
		TelegramID:  req.TelegramID,
		Description: strings.TrimSpace(req.Description),
		Amount:      amount,
		TTL:         time.Duration(req.TTLSeconds) * time.Second,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, services.NewInvoicePayload(inv))
}

func (s *Server) handleGetInvoice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "invoice id must be an integer")
		return
	}
	inv, err := s.deps.Invoices.GetInvoice(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, services.NewInvoicePayload(inv))
}

func (s *Server) handleGetInvoiceByExternal(w http.ResponseWriter, r *http.Request) {
	inv, err := s.deps.Invoices.GetInvoiceByExternalID(r.Context(), r.PathValue("externalID"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, services.NewInvoicePayload(inv))
}

type createWebhookRequest struct {
	URL string `json:"url"`
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	var req createWebhookRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	url := strings.TrimSpace(req.URL)
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		writeError(w, http.StatusBadRequest, "invalid_url", "url must be http(s)")
		return
	}
	endpoint, secret, err := s.deps.WebhookStore.CreateEndpoint(r.Context(), url)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "webhook_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":     endpoint.ID,
		"url":    endpoint.URL,
		"secret": secret,
	})
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	endpoints, err := s.deps.WebhookStore.ListEndpoints(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "webhook_error", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(endpoints))
	for _, e := range endpoints {
		out = append(out, map[string]any{
			"id":            e.ID,
			"url":           e.URL,
			"active":        e.Active,
			"last_error":    e.LastError,
			"failure_count": e.FailureCnt,
			"created_at":    e.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"endpoints": out})
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "id must be an integer")
		return
	}
	if err := s.deps.WebhookStore.Disable(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "webhook_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type createAPIKeyRequest struct {
	Name string `json:"name"`
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var req createAPIKeyRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "unnamed"
	}
	plaintext, key, err := s.deps.APIKeys.Issue(r.Context(), name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "api_key_error", err.Error())
		return
	}
	// The plaintext key is returned exactly once and never stored.
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         key.ID,
		"name":       key.Name,
		"prefix":     key.KeyPrefix,
		"api_key":    plaintext,
		"created_at": key.CreatedAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.deps.APIKeys.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "api_key_error", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		revoked := ""
		if k.RevokedAt != nil {
			revoked = k.RevokedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, map[string]any{
			"id":         k.ID,
			"name":       k.Name,
			"prefix":     k.KeyPrefix,
			"created_at": k.CreatedAt.UTC().Format(time.RFC3339),
			"revoked_at": revoked,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "id must be an integer")
		return
	}
	if err := s.deps.APIKeys.Revoke(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "api_key_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- helpers ----

func decodeJSON(r *http.Request, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// parseAmount prefers the exact base-unit field and falls back to the decimal
// string. Exactness matters: the decimal form is only a convenience.
func parseAmount(wei, human string) (*big.Int, error) {
	wei = strings.TrimSpace(wei)
	if wei != "" {
		v, ok := new(big.Int).SetString(wei, 10)
		if !ok || v.Sign() <= 0 {
			return nil, errors.New("amount_wei must be a positive integer string")
		}
		return v, nil
	}
	if strings.TrimSpace(human) == "" {
		return nil, errors.New("amount or amount_wei is required")
	}
	return money.Parse(human)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: code, Message: message})
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrInvoiceNotFound):
		writeError(w, http.StatusNotFound, "invoice_not_found", err.Error())
	case errors.Is(err, services.ErrInvoiceDuplicate):
		writeError(w, http.StatusConflict, "duplicate_external_id", err.Error())
	case errors.Is(err, services.ErrInvoiceAmount):
		writeError(w, http.StatusBadRequest, "invalid_amount", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}
