// Package chain wraps the JSON-RPC surface the payment system needs and
// normalizes block-tag handling for BSC.
package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

// Header is the minimal block identity needed for reorg detection.
type Header struct {
	Number    uint64
	Hash      common.Hash
	Parent    common.Hash
	Timestamp time.Time
}

// Log is one token Transfer event as returned by eth_getLogs.
type Log struct {
	BlockNumber uint64
	BlockHash   common.Hash
	TxHash      common.Hash
	TxIndex     uint
	LogIndex    uint
	Removed     bool
	From        common.Address
	To          common.Address
	Amount      *big.Int
}

// Client is a thin, testable wrapper around ethclient.
type Client struct {
	rpc     *ethclient.Client
	chainID *big.Int
}

// Dial connects to an HTTP(S) or WS(S) endpoint.
func Dial(ctx context.Context, url string) (*Client, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, errors.New("rpc url is required")
	}
	rpc, err := ethclient.DialContext(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", url, err)
	}
	return &Client{rpc: rpc}, nil
}

// Close releases the underlying connection.
func (c *Client) Close() {
	if c != nil && c.rpc != nil {
		c.rpc.Close()
	}
}

var errNotReady = errors.New("block not ready")

// ChainID returns and caches the chain id.
func (c *Client) ChainID(ctx context.Context) (*big.Int, error) {
	if c.chainID != nil {
		return c.chainID, nil
	}
	id, err := c.rpc.ChainID(ctx)
	if err != nil {
		return nil, fmt.Errorf("chain id: %w", err)
	}
	c.chainID = id
	return id, nil
}

// LatestBlock returns the current head number.
func (c *Client) LatestBlock(ctx context.Context) (uint64, error) {
	return c.rpc.BlockNumber(ctx)
}

// HeaderAt returns block identity for a number.
func (c *Client) HeaderAt(ctx context.Context, number uint64) (*Header, error) {
	h, err := c.rpc.HeaderByNumber(ctx, new(big.Int).SetUint64(number))
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return nil, errNotReady
		}
		return nil, err
	}
	if h == nil {
		return nil, errNotReady
	}
	return &Header{Number: h.Number.Uint64(), Hash: h.Hash(), Parent: h.ParentHash, Timestamp: time.Unix(int64(h.Time), 0)}, nil
}

// LatestHeader returns the current head identity.
func (c *Client) LatestHeader(ctx context.Context) (*Header, error) {
	h, err := c.rpc.HeaderByNumber(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &Header{Number: h.Number.Uint64(), Hash: h.Hash(), Parent: h.ParentHash, Timestamp: time.Unix(int64(h.Time), 0)}, nil
}

// HeaderByHash returns a header by hash, used to check reorged-away blocks.
func (c *Client) HeaderByHash(ctx context.Context, hash common.Hash) (*Header, error) {
	h, err := c.rpc.HeaderByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return nil, errNotReady
		}
		return nil, err
	}
	return &Header{Number: h.Number.Uint64(), Hash: h.Hash(), Parent: h.ParentHash, Timestamp: time.Unix(int64(h.Time), 0)}, nil
}

// TransferLogs streams Transfer(from,to,amount) logs for one token over an
// inclusive block range, decoding topics and data itself so callers never see
// raw ABI noise.
func (c *Client) TransferLogs(ctx context.Context, token common.Address, fromBlock, toBlock uint64, transferTopic common.Hash) ([]Log, error) {
	if toBlock < fromBlock {
		return nil, nil
	}
	q := ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(fromBlock),
		ToBlock:   new(big.Int).SetUint64(toBlock),
		Addresses: []common.Address{token},
		Topics:    [][]common.Hash{{transferTopic}},
	}
	raw, err := c.rpc.FilterLogs(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("getLogs %d-%d: %w", fromBlock, toBlock, err)
	}
	out := make([]Log, 0, len(raw))
	for _, l := range raw {
		if len(l.Topics) != 3 {
			continue
		}
		if l.Topics[0] != transferTopic {
			continue
		}
		out = append(out, Log{
			BlockNumber: l.BlockNumber,
			BlockHash:   l.BlockHash,
			TxHash:      l.TxHash,
			TxIndex:     l.TxIndex,
			LogIndex:    l.Index,
			Removed:     l.Removed,
			From:        common.BytesToAddress(l.Topics[1].Bytes()),
			To:          common.BytesToAddress(l.Topics[2].Bytes()),
			Amount:      new(big.Int).SetBytes(l.Data),
		})
	}
	return out, nil
}

// Receipt returns a transaction receipt.
func (c *Client) Receipt(ctx context.Context, hash common.Hash) (*types.Receipt, error) {
	r, err := c.rpc.TransactionReceipt(ctx, hash)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// ERC20BalanceOf reads the token balance of holder at head.
func (c *Client) ERC20BalanceOf(ctx context.Context, token, holder common.Address) (*big.Int, error) {
	data := make([]byte, 4+32)
	copy(data[:4], []byte{0x70, 0xa0, 0x82, 0x31}) // balanceOf(address)
	copy(data[4+12:], holder.Bytes())

	msg := ethereum.CallMsg{To: &token, Data: data}
	res, err := c.rpc.CallContract(ctx, msg, nil)
	if err != nil {
		return nil, fmt.Errorf("balanceOf(%s): %w", holder.Hex(), err)
	}
	if len(res) == 0 {
		return nil, fmt.Errorf("balanceOf(%s): empty result", holder.Hex())
	}
	return new(big.Int).SetBytes(res), nil
}

// Call performs an eth_call against a contract.
func (c *Client) Call(ctx context.Context, to common.Address, data []byte) ([]byte, error) {
	return c.rpc.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
}

// SendRawTransaction broadcasts a signed transaction.
func (c *Client) SendRawTransaction(ctx context.Context, tx *types.Transaction) error {
	return c.rpc.SendTransaction(ctx, tx)
}

// PendingNonceAt returns the next usable nonce for an account.
func (c *Client) PendingNonceAt(ctx context.Context, addr common.Address) (uint64, error) {
	return c.rpc.PendingNonceAt(ctx, addr)
}

// SuggestGasPrice returns the node's gas price suggestion.
func (c *Client) SuggestGasPrice(ctx context.Context) (*big.Int, error) {
	return c.rpc.SuggestGasPrice(ctx)
}

// EstimateGas estimates gas for a message.
func (c *Client) EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error) {
	return c.rpc.EstimateGas(ctx, msg)
}

// IsNotFound reports whether a header/receipt lookup found nothing (yet).
func IsNotFound(err error) bool {
	return errors.Is(err, errNotReady) || errors.Is(err, ethereum.NotFound)
}

// Raw exposes the underlying client for callers that need it (tests, deploy CLI).
func (c *Client) Raw() *ethclient.Client { return c.rpc }
