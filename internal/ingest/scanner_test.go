package ingest

import (
	"context"
	"errors"
	"testing"

	"github.com/verssache/bepsweep/internal/chain"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"
	"github.com/verssache/bepsweep/internal/observability"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
)

// fakeRPC serves a mutable chain so tests can reorg it under the scanner.
type fakeRPC struct {
	head   uint64
	hashes map[uint64]common.Hash
	logs   []chain.Log
}

func (f *fakeRPC) LatestBlock(context.Context) (uint64, error) { return f.head, nil }

func (f *fakeRPC) HeaderAt(_ context.Context, number uint64) (*chain.Header, error) {
	hash, ok := f.hashes[number]
	if !ok {
		return nil, errors.New("not found")
	}
	return &chain.Header{Number: number, Hash: hash}, nil
}

func (f *fakeRPC) TransferLogs(_ context.Context, _ common.Address, from, to uint64, _ common.Hash) ([]chain.Log, error) {
	out := make([]chain.Log, 0)
	for _, l := range f.logs {
		if l.BlockNumber >= from && l.BlockNumber <= to {
			out = append(out, l)
		}
	}
	return out, nil
}

type memCursor struct {
	block     uint64
	hash      string
	rewoundTo uint64
	advanced  uint64
}

func (c *memCursor) Get(context.Context, int64) (repositories.Cursor, error) {
	return repositories.Cursor{LastBlock: c.block, LastHash: c.hash}, nil
}
func (c *memCursor) Advance(_ context.Context, _ int64, block uint64, hash string) error {
	c.block, c.hash, c.advanced = block, hash, block
	return nil
}
func (c *memCursor) Rewind(_ context.Context, _ int64, block uint64, hash string) error {
	c.block, c.hash, c.rewoundTo = block, hash, block
	return nil
}

type memTransfers struct{ droppedBlocks []uint64 }

func (m *memTransfers) MarkDropped(_ context.Context, block uint64, _ string) (int64, error) {
	m.droppedBlocks = append(m.droppedBlocks, block)
	return 1, nil
}

func hashFor(block uint64, fork byte) common.Hash {
	var h common.Hash
	h[0] = fork
	h[31] = byte(block)
	return h
}

func newTestScanner(rpc RPC, cur *memCursor, tr *memTransfers, handler Handler) *Scanner {
	return NewScanner(Config{
		ChainID:       56,
		Token:         common.HexToAddress("0x55d398326f99059ff775485246999027b3197955"),
		TransferTopic: common.HexToHash("0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"),
		Confirmations: 2,
		BatchSize:     200,
		PollInterval:  1,
	}, rpc, cur, tr, handler, nil, observability.NewMetrics(), zap.NewNop())
}

func TestScanAdvancesCursorAndHandsOffTransfers(t *testing.T) {
	hashes := map[uint64]common.Hash{}
	for b := uint64(1); b <= 120; b++ {
		hashes[b] = hashFor(b, 0xAA)
	}
	rpc := &fakeRPC{head: 120, hashes: hashes, logs: []chain.Log{{
		BlockNumber: 100,
		BlockHash:   hashFor(100, 0xAA),
		TxHash:      common.HexToHash("0xdead"),
		LogIndex:    1,
		From:        common.HexToAddress("0x1111111111111111111111111111111111111111"),
		To:          common.HexToAddress("0x2222222222222222222222222222222222222222"),
		Amount:      common.Big1,
	}}}

	// Log at block 100 falls inside the first scanned window: head=120 with
	// confirmations=2 caps the window at 118, and from=1.
	var got []*models.ChainTransfer
	scanner := newTestScanner(rpc, &memCursor{}, &memTransfers{}, func(_ context.Context, transfers []*models.ChainTransfer) error {
		got = append(got, transfers...)
		return nil
	})

	if err := scanner.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("handler got %d transfers, want 1", len(got))
	}
	if got[0].TxHash != common.HexToHash("0xdead").Hex() || got[0].LogIndex != 1 {
		t.Fatalf("unexpected transfer %+v", got[0])
	}
}

func TestReorgRewindsAndDropsTransfers(t *testing.T) {
	hashes := map[uint64]common.Hash{}
	for b := uint64(1); b <= 120; b++ {
		hashes[b] = hashFor(b, 0xAA)
	}
	rpc := &fakeRPC{head: 120, hashes: hashes}
	cur := &memCursor{block: 110, hash: hashFor(110, 0xAA).Hex()}
	tr := &memTransfers{}
	scanner := newTestScanner(rpc, cur, tr, func(context.Context, []*models.ChainTransfer) error { return nil })

	// Fork replaces blocks 100..120.
	for b := uint64(100); b <= 120; b++ {
		rpc.hashes[b] = hashFor(b, 0xBB)
	}

	if err := scanner.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// Default rewind window is max(MaxReorgDepth=64, 2*Confirmations=4) = 64.
	const wantRewind = 110 - 64
	if cur.rewoundTo != wantRewind {
		t.Fatalf("rewound to %d, want %d", cur.rewoundTo, wantRewind)
	}
	if len(tr.droppedBlocks) != 64 {
		t.Fatalf("dropped %d blocks, want 64", len(tr.droppedBlocks))
	}
	if scanner.Status().Cursor != wantRewind {
		t.Fatalf("status cursor = %d, want %d", scanner.Status().Cursor, wantRewind)
	}
}
