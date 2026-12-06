package main

import (
	"context"

	"github.com/verssache/bepsweep/internal/ingest"
)

// healthSource adapts the ingest scanner to the API's HealthSource interface.
type healthSource struct {
	scanner *ingest.Scanner
}

func newHealthSource(scanner *ingest.Scanner) *healthSource {
	return &healthSource{scanner: scanner}
}

// GetStatus lets the API map the status to an HTTP code without importing this
// type from the main package.
func (h healthBody) GetStatus() string { return h.Status }

// healthBody mirrors api.Health without importing the api package from the
// main wiring twice; the field set is identical.
type healthBody struct {
	Status      string `json:"status"`
	ChainHead   uint64 `json:"chain_head"`
	IngestBlock uint64 `json:"ingest_block"`
	LagBlocks   uint64 `json:"lag_blocks"`
	WSConnected bool   `json:"ws_connected"`
	LastIngest  string `json:"last_ingest_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

// Health reports ingest state. "degraded" means the cursor is far behind the
// chain head or the last tick failed; deposits still flow via polling.
func (h *healthSource) Health(_ context.Context) any {
	if h.scanner == nil {
		return healthBody{Status: "ok"}
	}
	st := h.scanner.Status()
	out := healthBody{
		Status:      "ok",
		ChainHead:   st.Head,
		IngestBlock: st.Cursor,
		LagBlocks:   st.Lag,
		WSConnected: st.WSConnected,
		LastError:   st.LastError,
	}
	if !st.LastRun.IsZero() {
		out.LastIngest = st.LastRun.UTC().Format("2006-01-02T15:04:05Z")
	}
	if st.Head > 0 && st.Lag > 100 {
		out.Status = "degraded"
	}
	if st.LastError != "" {
		out.Status = "degraded"
	}
	return out
}
