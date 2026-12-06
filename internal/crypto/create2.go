// Package crypto isolates chain primitives: CREATE2 prediction, factory ABI
// helpers and ERC-20 amount formatting. No network I/O lives here.
package crypto

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	gethcrypto "github.com/ethereum/go-ethereum/crypto"
)

const create2SaltDomain = "bepsweep:create2-deposit-wallet"

// ForwarderFactoryABI is the v3 factory surface: immutable token/collector,
// owner-controlled operator rotation with a timelock.
const ForwarderFactoryABI = `[
 {"inputs":[{"internalType":"address","name":"token_","type":"address"},{"internalType":"address","name":"collector_","type":"address"},{"internalType":"address","name":"operator_","type":"address"},{"internalType":"address","name":"owner_","type":"address"}],"stateMutability":"nonpayable","type":"constructor"},
 {"inputs":[],"name":"token","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"collector","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"operator","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"owner","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"pendingOperator","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"operatorChangeTime","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},
 {"inputs":[],"name":"OPERATOR_CHANGE_DELAY","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},
 {"inputs":[{"internalType":"address","name":"next","type":"address"}],"name":"proposeOperator","outputs":[],"stateMutability":"nonpayable","type":"function"},
 {"inputs":[],"name":"cancelOperatorChange","outputs":[],"stateMutability":"nonpayable","type":"function"},
 {"inputs":[],"name":"acceptOperator","outputs":[],"stateMutability":"nonpayable","type":"function"},
 {"inputs":[{"internalType":"bytes32","name":"salt","type":"bytes32"}],"name":"predictAddress","outputs":[{"internalType":"address","name":"predicted","type":"address"}],"stateMutability":"view","type":"function"},
 {"inputs":[{"internalType":"bytes32","name":"salt","type":"bytes32"}],"name":"deployAndSweep","outputs":[{"internalType":"address","name":"forwarder","type":"address"},{"internalType":"uint256","name":"amount","type":"uint256"}],"stateMutability":"nonpayable","type":"function"}
]`

type Create2SaltInput struct {
	ChainID           int64
	AllocationID      string
	DerivationVersion string
}

type Create2SweepInput struct {
	FactoryAddress   string
	WalletAddress    string
	Salt             string
	TokenAddress     string
	CollectorAddress string
}

type NormalizedCreate2SweepInput struct {
	FactoryAddress   common.Address
	WalletAddress    common.Address
	Salt             common.Hash
	TokenAddress     common.Address
	CollectorAddress common.Address
}

// PredictCreate2Address applies the EVM CREATE2 formula.
func PredictCreate2Address(factory common.Address, salt common.Hash, initCodeHash common.Hash) common.Address {
	data := make([]byte, 0, 1+20+32+32)
	data = append(data, 0xff)
	data = append(data, factory.Bytes()...)
	data = append(data, salt.Bytes()...)
	data = append(data, initCodeHash.Bytes()...)
	return common.BytesToAddress(gethcrypto.Keccak256(data)[12:])
}

// ComputeForwarderInitCodeHash hashes creation bytecode plus constructor args.
func ComputeForwarderInitCodeHash(forwarderBytecodeHex string, token common.Address, collector common.Address) (common.Hash, error) {
	bytecode := common.FromHex(strings.TrimSpace(forwarderBytecodeHex))
	if len(bytecode) == 0 {
		return common.Hash{}, errors.New("forwarder bytecode is required")
	}
	addressType, err := abi.NewType("address", "", nil)
	if err != nil {
		return common.Hash{}, fmt.Errorf("create address ABI type: %w", err)
	}
	encodedArgs, err := abi.Arguments{{Type: addressType}, {Type: addressType}}.Pack(token, collector)
	if err != nil {
		return common.Hash{}, fmt.Errorf("encode forwarder constructor args: %w", err)
	}
	initCode := make([]byte, 0, len(bytecode)+len(encodedArgs))
	initCode = append(initCode, bytecode...)
	initCode = append(initCode, encodedArgs...)
	return gethcrypto.Keccak256Hash(initCode), nil
}

// DeriveCreate2Salt is domain-separated so salts cannot collide across chains,
// derivation versions or allocation kinds.
func DeriveCreate2Salt(input Create2SaltInput) (common.Hash, error) {
	allocationID := strings.TrimSpace(input.AllocationID)
	version := strings.TrimSpace(input.DerivationVersion)
	if input.ChainID <= 0 {
		return common.Hash{}, errors.New("chain ID must be positive")
	}
	if allocationID == "" {
		return common.Hash{}, errors.New("allocation ID is required")
	}
	if version == "" {
		return common.Hash{}, errors.New("derivation version is required")
	}
	material := fmt.Sprintf("%s|chain:%d|version:%s|allocation:%s", create2SaltDomain, input.ChainID, version, allocationID)
	return gethcrypto.Keccak256Hash([]byte(material)), nil
}

func NormalizeCreate2SweepInput(input Create2SweepInput) (NormalizedCreate2SweepInput, error) {
	factoryAddress, err := requireHexAddress("factory address", input.FactoryAddress)
	if err != nil {
		return NormalizedCreate2SweepInput{}, err
	}
	walletAddress, err := requireHexAddress("wallet address", input.WalletAddress)
	if err != nil {
		return NormalizedCreate2SweepInput{}, err
	}
	tokenAddress, err := requireHexAddress("token address", input.TokenAddress)
	if err != nil {
		return NormalizedCreate2SweepInput{}, err
	}
	collectorAddress, err := requireHexAddress("collector address", input.CollectorAddress)
	if err != nil {
		return NormalizedCreate2SweepInput{}, err
	}
	salt, err := requireHexHash("salt", input.Salt)
	if err != nil {
		return NormalizedCreate2SweepInput{}, err
	}
	return NormalizedCreate2SweepInput{
		FactoryAddress:   factoryAddress,
		WalletAddress:    walletAddress,
		Salt:             salt,
		TokenAddress:     tokenAddress,
		CollectorAddress: collectorAddress,
	}, nil
}

func PackDeployAndSweep(salt common.Hash) ([]byte, error) {
	return packFactory("deployAndSweep", salt)
}

func PackPredictAddress(salt common.Hash) ([]byte, error) {
	return packFactory("predictAddress", salt)
}

func packFactory(method string, args ...any) ([]byte, error) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		return nil, fmt.Errorf("parse forwarder factory ABI: %w", err)
	}
	return factoryABI.Pack(method, args...)
}

func PackFactoryConstructor(factoryBytecodeHex string, token, collector, operator, owner common.Address) (string, error) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		return "", fmt.Errorf("parse forwarder factory ABI: %w", err)
	}
	constructorArgs, err := factoryABI.Pack("", token, collector, operator, owner)
	if err != nil {
		return "", fmt.Errorf("pack forwarder factory constructor: %w", err)
	}
	bytecode := common.FromHex(strings.TrimSpace(factoryBytecodeHex))
	if len(bytecode) == 0 {
		return "", errors.New("factory bytecode is required")
	}
	encoded := make([]byte, 0, len(bytecode)+len(constructorArgs))
	encoded = append(encoded, bytecode...)
	encoded = append(encoded, constructorArgs...)
	return "0x" + common.Bytes2Hex(encoded), nil
}

// VerifyERC20Transfer checks a receipt for the exact expected token transfer.
func VerifyERC20Transfer(receipt *types.Receipt, token, from, to common.Address, expectedAmount *big.Int) error {
	if receipt == nil {
		return errors.New("receipt is required")
	}
	if expectedAmount == nil || expectedAmount.Sign() <= 0 {
		return errors.New("expected transfer amount must be positive")
	}
	transferTopic := common.HexToHash(TransferEventSignature)
	fromTopic := common.BytesToHash(from.Bytes())
	toTopic := common.BytesToHash(to.Bytes())
	for _, log := range receipt.Logs {
		if log == nil || log.Address != token || len(log.Topics) != 3 {
			continue
		}
		if log.Topics[0] != transferTopic || log.Topics[1] != fromTopic || log.Topics[2] != toTopic {
			continue
		}
		if new(big.Int).SetBytes(log.Data).Cmp(expectedAmount) == 0 {
			return nil
		}
	}
	return fmt.Errorf("missing ERC20 Transfer from %s to %s for amount %s", from.Hex(), to.Hex(), expectedAmount.String())
}

func UnpackPredictAddress(result []byte) (common.Address, error) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		return common.Address{}, fmt.Errorf("parse forwarder factory ABI: %w", err)
	}
	values, err := factoryABI.Unpack("predictAddress", result)
	if err != nil {
		return common.Address{}, fmt.Errorf("unpack predictAddress result: %w", err)
	}
	if len(values) != 1 {
		return common.Address{}, fmt.Errorf("predictAddress returned %d values, want 1", len(values))
	}
	address, ok := values[0].(common.Address)
	if !ok {
		return common.Address{}, fmt.Errorf("predictAddress returned %T, want common.Address", values[0])
	}
	return address, nil
}

func UnpackDeployAndSweep(result []byte) (common.Address, *big.Int, error) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		return common.Address{}, nil, fmt.Errorf("parse forwarder factory ABI: %w", err)
	}
	values, err := factoryABI.Unpack("deployAndSweep", result)
	if err != nil {
		return common.Address{}, nil, fmt.Errorf("unpack deployAndSweep result: %w", err)
	}
	if len(values) != 2 {
		return common.Address{}, nil, fmt.Errorf("deployAndSweep returned %d values, want 2", len(values))
	}
	forwarder, ok := values[0].(common.Address)
	if !ok {
		return common.Address{}, nil, fmt.Errorf("deployAndSweep forwarder returned %T, want common.Address", values[0])
	}
	amount, ok := values[1].(*big.Int)
	if !ok {
		return common.Address{}, nil, fmt.Errorf("deployAndSweep amount returned %T, want *big.Int", values[1])
	}
	return forwarder, amount, nil
}

func requireHexAddress(name, value string) (common.Address, error) {
	value = strings.TrimSpace(value)
	if !common.IsHexAddress(value) {
		return common.Address{}, fmt.Errorf("%s must be a hex address", name)
	}
	return common.HexToAddress(value), nil
}

func requireHexHash(name, value string) (common.Hash, error) {
	value = strings.TrimSpace(value)
	if len(value) != 66 || !strings.HasPrefix(value, "0x") {
		return common.Hash{}, fmt.Errorf("%s must be a 32-byte hex value", name)
	}
	b := common.FromHex(value)
	if len(b) != 32 {
		return common.Hash{}, fmt.Errorf("%s must be a 32-byte hex value", name)
	}
	return common.HexToHash(value), nil
}
