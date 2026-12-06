package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/verssache/bepsweep/internal/observability"

	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

// HeadListener keeps a resumable websocket subscription to newHeads. Its only
// job is to reduce detection latency by waking the scanner; losing the socket
// costs seconds, not money.
type HeadListener struct {
	url     string
	logger  *zap.Logger
	metrics *observability.Metrics

	wake    chan struct{}
	mu      sync.RWMutex
	conn    *websocket.Conn
	synced  bool
	lastMsg atomic.Int64
}

const (
	initialBackoff = time.Second
	maxBackoff     = 30 * time.Second
)

func NewHeadListener(url string, metrics *observability.Metrics, logger *zap.Logger) *HeadListener {
	return &HeadListener{
		url:     url,
		logger:  logger,
		metrics: metrics,
		wake:    make(chan struct{}, 1),
	}
}

// Wake implements Scanner's Kicker.
func (l *HeadListener) Wake() <-chan struct{} { return l.wake }

// Synced reports whether the socket is currently subscribed.
func (l *HeadListener) Synced() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.synced
}

// Run blocks until ctx is cancelled, reconnecting with exponential backoff.
func (l *HeadListener) Run(ctx context.Context) {
	if l.url == "" {
		l.logger.Info("Websocket disabled; ingest uses polling only")
		return
	}
	backoff := initialBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		err := l.session(ctx)
		if ctx.Err() != nil {
			return
		}
		l.logger.Warn("Websocket session ended", zap.Error(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < maxBackoff {
			backoff *= 2
		}
	}
}

func (l *HeadListener) session(ctx context.Context) error {
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, l.url, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()

	l.mu.Lock()
	l.conn = conn
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.conn = nil
		l.synced = false
		l.mu.Unlock()
	}()

	subscribe := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "eth_subscribe",
		"params":  []any{"newHeads"},
	}
	if err := conn.WriteJSON(subscribe); err != nil {
		return err
	}

	// Cancellation unblocks ReadJSON by closing the socket.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
		}
		_ = conn.Close()
	}()

	subscribed := false
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ping.C:
				_ = conn.WriteMessage(websocket.PingMessage, nil)
			}
		}
	}()

	for {
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		l.lastMsg.Store(time.Now().Unix())
		l.metrics.LastWSUnix.Set(time.Now().Unix())

		var msg struct {
			Result json.RawMessage `json:"result"`
			Method string          `json:"method"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if msg.Error != nil {
			return errors.New(msg.Error.Message)
		}
		if !subscribed && len(msg.Result) > 0 {
			subscribed = true
			l.mu.Lock()
			l.synced = true
			l.mu.Unlock()
			l.logger.Info("Subscribed to newHeads", zap.String("url", l.url))
			l.kick()
			continue
		}
		if msg.Method == "eth_subscription" {
			l.kick()
		}
	}
}

// kick is non-blocking: a pending wake already covers this block.
func (l *HeadListener) kick() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// LastMessageAt returns the last message time (zero if never).
func (l *HeadListener) LastMessageAt() time.Time {
	ts := l.lastMsg.Load()
	if ts == 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0)
}
