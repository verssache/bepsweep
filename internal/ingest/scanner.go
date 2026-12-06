// Package ingest is the durable, restart-safe side of deposit detection.
//
// The websocket listener only wakes this loop early; it is never the source of
// truth. Truth is: (1) a resumable block cursor in Postgres, (2) eth_getLogs
// over [cursor+1, head], (3) per-block hash checks that catch reorgs before a
// transfer can be credited.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/observability"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
)

// Handler consumes transfers for a single block range. It is called while the
// scanner holds its batch lock, so implementations may assume serial delivery.
type Handler func(ctx context.Context, transfers []*models.ChainTransfer) error

// Kicker is implemented by the websocket listener; the scanner asks it to
// notify on new blocks and to report liveness.
type Kicker interface {
	// Wake returns a channel that receives a value when the listener believes
	// a new block may exist. The scanner additionally polls on a timer, so a
	// missing wake only adds latency, never data loss.
	Wake() <-chan struct{}
	Synced() bool
}

type Config struct {
	ChainID       int64
	Token         common.Address
	TransferTopic common.Hash
	Confirmations int
	BatchSize     uint64
	PollInterval  time.Duration
	RPCQuietWait  time.Duration
	StartBlock    uint64 // used only on first run when no cursor exists
	MaxReorgDepth uint64
}

// RPC is the slice of the chain client the scanner needs. Keeping it narrow
// makes reorg handling deterministically testable.
type RPC interface {
	LatestBlock(ctx context.Context) (uint64, error)
	HeaderAt(ctx context.Context, number uint64) (*chain.Header, error)
	TransferLogs(ctx context.Context, token common.Address, fromBlock, toBlock uint64, transferTopic common.Hash) ([]chain.Log, error)
}

// CursorStore and TransferStore are the persistence primitives the scanner
// needs; interfaces keep the reorg logic testable without a database.
type CursorStore interface {
	Get(ctx context.Context, chainID int64) (repositories.Cursor, error)
	Advance(ctx context.Context, chainID int64, block uint64, hash string) error
	Rewind(ctx context.Context, chainID int64, block uint64, hash string) error
}

type TransferStore interface {
	MarkDropped(ctx context.Context, blockNumber uint64, exceptHash string) (int64, error)
}

type Scanner struct {
	cfg       Config
	rpc       RPC
	cursor    CursorStore
	transfers TransferStore
	handler   Handler
	kicker    Kicker
	metrics   *observability.Metrics
	logger    *zap.Logger

	mu      sync.Mutex
	head    uint64
	cursorN uint64
	lastErr error
	lastRun time.Time
}

func NewScanner(
	cfg Config,
	rpc RPC,
	cursor CursorStore,
	transfers TransferStore,
	handler Handler,
	kicker Kicker,
	metrics *observability.Metrics,
	logger *zap.Logger,
) *Scanner {
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 200
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 3 * time.Second
	}
	if cfg.MaxReorgDepth == 0 {
		cfg.MaxReorgDepth = 64
	}
	return &Scanner{
		cfg: cfg, rpc: rpc, cursor: cursor, transfers: transfers,
		handler: handler, kicker: kicker, metrics: metrics, logger: logger,
	}
}

// Status is a snapshot for /healthz.
type Status struct {
	Head        uint64
	Cursor      uint64
	Lag         uint64
	LastError   string
	LastRun     time.Time
	WSConnected bool
}

func (s *Scanner) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Head: s.head, Cursor: s.cursorN, LastRun: s.lastRun}
	if s.head >= s.cursorN {
		st.Lag = s.head - s.cursorN
	}
	if s.lastErr != nil {
		st.LastError = s.lastErr.Error()
	}
	if s.kicker != nil {
		st.WSConnected = s.kicker.Synced()
	}
	return st
}

// Run is the only entry point. It never returns while ctx lives and every commit
// is durable before the next block is fetched.
func (s *Scanner) Run(ctx context.Context) error {
	cursor, err := s.cursor.Get(ctx, s.cfg.ChainID)
	if err != nil {
		return fmt.Errorf("load cursor: %w", err)
	}
	s.cursorN = cursor.LastBlock
	s.mu.Lock()
	loaded := s.cursorN
	s.mu.Unlock()
	if loaded == 0 && s.cfg.StartBlock > 0 {
		s.mu.Lock()
		s.cursorN = s.cfg.StartBlock - 1
		s.mu.Unlock()
	}
	s.logger.Info("Ingest loop starting",
		zap.Int64("chain_id", s.cfg.ChainID),
		zap.Uint64("cursor", s.cursorN),
		zap.String("token", s.cfg.Token.Hex()))

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}

		delay := s.cfg.PollInterval
		if err := s.tick(ctx); err != nil {
			s.setErr(err)
			s.logger.Warn("Ingest tick failed", zap.Error(err))
			delay = 2 * s.cfg.PollInterval
		} else {
			s.setErr(nil)
		}

		// If we have a websocket and are caught up, wait for the next wake
		// instead of polling; still bounded so a dead listener cannot stall us.
		s.mu.Lock()
		caughtUp := s.cursorN >= s.head
		s.mu.Unlock()
		if caughtUp && s.kicker != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-s.kicker.Wake():
			case <-time.After(10 * s.cfg.PollInterval):
			}
		}
		timer.Reset(delay)
	}
}

func (s *Scanner) setErr(err error) {
	s.mu.Lock()
	s.lastErr = err
	s.lastRun = time.Now()
	s.mu.Unlock()
}

// tick advances the cursor by at most one batch and kicks the handler.
func (s *Scanner) tick(ctx context.Context) error {
	head, err := s.rpc.LatestBlock(ctx)
	if err != nil {
		return fmt.Errorf("head: %w", err)
	}

	// Re-read the durable cursor every tick. Cheap (one indexed row) and makes
	// a restart, a concurrent rewind, or an operator edit impossible to miss.
	cursor, err := s.cursor.Get(ctx, s.cfg.ChainID)
	if err != nil {
		return fmt.Errorf("load cursor: %w", err)
	}
	s.mu.Lock()
	s.head = head
	s.cursorN = cursor.LastBlock
	from := s.cursorN + 1
	s.mu.Unlock()

	if head == 0 {
		return nil
	}
	// Leave the most recent blocks unscanned: they are far more likely to be
	// reorged, and confirmation credit runs separately anyway.
	to := head
	if head > uint64(s.cfg.Confirmations) {
		to = head - uint64(s.cfg.Confirmations)
	}

	if from > to {
		s.metrics.ObserveIngest(head, s.cursorN, time.Now())
		return nil
	}
	if to-from+1 > s.cfg.BatchSize {
		to = from + s.cfg.BatchSize - 1
	}

	// Reorg check: the block we last committed must still be the canonical
	// parent of our next block.
	if s.cursorN >= 1 {
		if err := s.verifyCursorStillCanonical(ctx); err != nil {
			if errors.Is(err, errReorg) {
				return nil // verifyCursorStillCanonical has already rewound
			}
			return err
		}
	}

	logs, err := s.rpc.TransferLogs(ctx, s.cfg.Token, from, to, s.cfg.TransferTopic)
	if err != nil {
		return err
	}

	if len(logs) > 0 {
		transfers := make([]*models.ChainTransfer, 0, len(logs))
		for _, l := range logs {
			if l.Removed {
				continue
			}
			transfers = append(transfers, &models.ChainTransfer{
				ChainID:     s.cfg.ChainID,
				BlockNumber: l.BlockNumber,
				BlockHash:   l.BlockHash.Hex(),
				TxHash:      l.TxHash.Hex(),
				LogIndex:    uint32(l.LogIndex),
				TxIndex:     uint32(l.TxIndex),
				Token:       s.cfg.Token.Hex(),
				FromAddress: l.From.Hex(),
				ToAddress:   l.To.Hex(),
				AmountWei:   l.Amount,
				Status:      models.TransferStatusDetected,
				DetectedAt:  time.Now(),
			})
		}
		if err := s.handler(ctx, transfers); err != nil {
			return fmt.Errorf("handle transfers: %w", err)
		}
		s.metrics.ChainTransfers.Add(uint64(len(transfers)))
	}

	// Commit the cursor only after the handler has sustained all rows.
	lastHash, err := s.blockHash(ctx, to)
	if err != nil {
		return err
	}
	if err := s.cursor.Advance(ctx, s.cfg.ChainID, to, lastHash); err != nil {
		return fmt.Errorf("advance cursor: %w", err)
	}

	s.mu.Lock()
	s.cursorN = to
	s.mu.Unlock()
	s.metrics.BlocksProcessed.Add(to - from + 1)
	s.metrics.ObserveIngest(head, to, time.Now())
	return nil
}

var errReorg = errors.New("reorg detected")

// verifyCursorStillCanonical compares the stored block hash against the node.
// On a mismatch every transfer in the rewind window is marked dropped and the
// cursor is moved back by max(MaxReorgDepth, 2*Confirmations) so the fork is
// re-scanned. Rewinding is idempotent: re-scanning re-inserts the transfers that
// survived and UNIQUE(chain_id, tx_hash, log_index) absorbs the rest.
func (s *Scanner) verifyCursorStillCanonical(ctx context.Context) error {
	cursor, err := s.cursor.Get(ctx, s.cfg.ChainID)
	if err != nil {
		return err
	}
	if cursor.LastBlock == 0 || cursor.LastHash == "" {
		return nil
	}
	hdr, err := s.rpc.HeaderAt(ctx, cursor.LastBlock)
	if err != nil {
		if chain.IsNotFound(err) {
			return nil
		}
		return err
	}
	if hdr.Hash.Hex() == cursor.LastHash {
		return nil
	}

	s.metrics.ReorgsDetected.Inc()
	s.logger.Warn("Reorg under ingest cursor",
		zap.Uint64("block", cursor.LastBlock),
		zap.String("stored", cursor.LastHash),
		zap.String("canonical", hdr.Hash.Hex()))

	rewindDepth := s.cfg.MaxReorgDepth
	if min := uint64(2 * s.cfg.Confirmations); rewindDepth < min {
		rewindDepth = min
	}
	target := uint64(0)
	if cursor.LastBlock > rewindDepth {
		target = cursor.LastBlock - rewindDepth
	}

	for block := cursor.LastBlock; block > target; block-- {
		h, err := s.rpc.HeaderAt(ctx, block)
		if err != nil {
			if !chain.IsNotFound(err) {
				return err
			}
			continue
		}
		if _, err := s.transfers.MarkDropped(ctx, block, h.Hash.Hex()); err != nil {
			return err
		}
	}

	newHash, err := s.blockHash(ctx, target)
	if err != nil {
		return err
	}
	if err := s.cursor.Rewind(ctx, s.cfg.ChainID, target, newHash); err != nil {
		return err
	}
	s.mu.Lock()
	s.cursorN = target
	s.mu.Unlock()
	s.logger.Warn("Ingest cursor rewound", zap.Uint64("from", cursor.LastBlock), zap.Uint64("to", target))
	return errReorg
}

func (s *Scanner) blockHash(ctx context.Context, number uint64) (string, error) {
	hdr, err := s.rpc.HeaderAt(ctx, number)
	if err != nil {
		return "", fmt.Errorf("header %d: %w", number, err)
	}
	return hdr.Hash.Hex(), nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
