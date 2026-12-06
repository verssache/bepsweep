// Package observability provides a dependency-free metrics registry and the
// named metric set the application writes to. Prometheus text format is served
// from /metrics by the API server.
package observability

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Registry holds every metric instance. It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	metrics []promMetric
	byName  map[string]promMetric
}

type promMetric interface {
	writeProm(io.Writer)
	name() string
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]promMetric)}
}

func (r *Registry) register(m promMetric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byName[m.name()]; exists {
		panic(fmt.Sprintf("metric %q registered twice", m.name()))
	}
	r.byName[m.name()] = m
	r.metrics = append(r.metrics, m)
}

// Counter is a monotonically increasing metric.
type Counter struct {
	metricName string
	help       string
	value      atomic.Uint64
}

func (r *Registry) Counter(name, help string) *Counter {
	c := &Counter{metricName: name, help: help}
	r.register(c)
	return c
}

func (c *Counter) Inc()          { c.value.Add(1) }
func (c *Counter) Add(n uint64)  { c.value.Add(n) }
func (c *Counter) Value() uint64 { return c.value.Load() }
func (c *Counter) name() string  { return c.metricName }

func (c *Counter) writeProm(w io.Writer) {
	writeHelp(w, c.metricName, c.help, "counter")
	fmt.Fprintf(w, "%s %d\n", c.metricName, c.value.Load())
}

// Gauge is a value that goes up and down.
type Gauge struct {
	metricName string
	help       string
	value      atomic.Int64
}

func (r *Registry) Gauge(name, help string) *Gauge {
	g := &Gauge{metricName: name, help: help}
	r.register(g)
	return g
}

func (g *Gauge) Set(v int64)  { g.value.Store(v) }
func (g *Gauge) Add(n int64)  { g.value.Add(n) }
func (g *Gauge) Value() int64 { return g.value.Load() }
func (g *Gauge) name() string { return g.metricName }

func (g *Gauge) writeProm(w io.Writer) {
	writeHelp(w, g.metricName, g.help, "gauge")
	fmt.Fprintf(w, "%s %d\n", g.metricName, g.value.Load())
}

// WritePrometheus renders every registered metric in text exposition format.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.RLock()
	metrics := make([]promMetric, len(r.metrics))
	copy(metrics, r.metrics)
	r.mu.RUnlock()

	sort.Slice(metrics, func(i, j int) bool { return metrics[i].name() < metrics[j].name() })
	for _, m := range metrics {
		m.writeProm(w)
	}
	return nil
}

func writeHelp(w io.Writer, name, help, kind string) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, strings.ReplaceAll(help, "\n", " "))
	fmt.Fprintf(w, "# TYPE %s %s\n", name, kind)
}

// Metrics is the named metric set shared by the services.
type Metrics struct {
	Registry *Registry

	BlocksProcessed   *Counter
	ChainTransfers    *Counter
	DepositsDetected  *Counter
	DepositsCredited  *Counter
	DepositOrphans    *Counter
	InvoicesPaid      *Counter
	InvoiceExpired    *Counter
	SweepsSucceeded   *Counter
	SweepsFailed      *Counter
	ReorgsDetected    *Counter
	WebhooksDelivered *Counter
	WebhooksFailed    *Counter
	ReconcileRuns     *Counter
	LedgerCredits     *Counter
	LedgerDebits      *Counter

	ChainHead       *Gauge
	IngestCursor    *Gauge
	IngestLagBlocks *Gauge
	PendingDeposits *Gauge
	LastIngestUnix  *Gauge
	LastWSUnix      *Gauge
	LiabilityWei    *Gauge
	CollectorWei    *Gauge
}

// NewMetrics builds the standard metric set on a fresh registry.
func NewMetrics() *Metrics {
	r := NewRegistry()
	return &Metrics{
		Registry:          r,
		BlocksProcessed:   r.Counter("bepsweep_blocks_processed_total", "Blocks scanned by the durable ingest loop."),
		ChainTransfers:    r.Counter("bepsweep_chain_transfers_total", "Token transfers observed for the settlement token."),
		DepositsDetected:  r.Counter("bepsweep_deposits_detected_total", "Transfers routed to a deposit address."),
		DepositsCredited:  r.Counter("bepsweep_deposits_credited_total", "Deposits credited to a ledger account."),
		DepositOrphans:    r.Counter("bepsweep_deposit_orphans_total", "Transfers to unknown addresses (no wallet, no invoice)."),
		InvoicesPaid:      r.Counter("bepsweep_invoices_paid_total", "Invoices fully paid."),
		InvoiceExpired:    r.Counter("bepsweep_invoices_expired_total", "Invoices expired without full payment."),
		SweepsSucceeded:   r.Counter("bepsweep_sweeps_succeeded_total", "CREATE2 sweeps confirmed on-chain."),
		SweepsFailed:      r.Counter("bepsweep_sweeps_failed_total", "CREATE2 sweeps that reverted or could not be verified."),
		ReorgsDetected:    r.Counter("bepsweep_reorgs_detected_total", "Blocks whose hash changed under the ingest cursor."),
		WebhooksDelivered: r.Counter("bepsweep_webhooks_delivered_total", "Webhook deliveries acknowledged with 2xx."),
		WebhooksFailed:    r.Counter("bepsweep_webhooks_failed_total", "Webhook deliveries that exhausted retries."),
		ReconcileRuns:     r.Counter("bepsweep_reconcile_runs_total", "Liability reconciliation runs."),
		LedgerCredits:     r.Counter("bepsweep_ledger_credits_total", "Credit entries written to the ledger."),
		LedgerDebits:      r.Counter("bepsweep_ledger_debits_total", "Debit entries written to the ledger."),

		ChainHead:       r.Gauge("bepsweep_chain_head_block", "Latest block observed from the RPC endpoint."),
		IngestCursor:    r.Gauge("bepsweep_ingest_cursor_block", "Highest block fully committed by the ingest loop."),
		IngestLagBlocks: r.Gauge("bepsweep_ingest_lag_blocks", "Chain head minus ingest cursor."),
		PendingDeposits: r.Gauge("bepsweep_pending_deposits", "Unconfirmed deposits in the database."),
		LastIngestUnix:  r.Gauge("bepsweep_last_ingest_unix_seconds", "Unix time of the last committed ingest batch."),
		LastWSUnix:      r.Gauge("bepsweep_last_ws_message_unix_seconds", "Unix time of the last websocket message."),
		LiabilityWei:    r.Gauge("bepsweep_user_liability_wei", "Sum of user balances (base units, truncated to int64 for export)."),
		CollectorWei:    r.Gauge("bepsweep_collector_balance_wei", "Collector token balance (base units, truncated to int64 for export)."),
	}
}

// ObserveIngest records a committed batch and its lag.
func (m *Metrics) ObserveIngest(head, cursor uint64, at time.Time) {
	m.ChainHead.Set(int64(head))
	m.IngestCursor.Set(int64(cursor))
	if head >= cursor {
		m.IngestLagBlocks.Set(int64(head - cursor))
	} else {
		m.IngestLagBlocks.Set(0)
	}
	m.LastIngestUnix.Set(at.Unix())
}
