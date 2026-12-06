package crypto

import (
	"encoding/hex"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	gethcrypto "github.com/ethereum/go-ethereum/crypto"
)

func TestPredictCreate2AddressUsesEVMFormula(t *testing.T) {
	factory := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")
	salt := common.HexToHash("0x000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	initCodeHash := common.HexToHash("0x1111111111111111111111111111111111111111111111111111111111111111")

	bytes := []byte{0xff}
	bytes = append(bytes, factory.Bytes()...)
	bytes = append(bytes, salt.Bytes()...)
	bytes = append(bytes, initCodeHash.Bytes()...)
	expected := common.BytesToAddress(gethcrypto.Keccak256(bytes)[12:])

	got := PredictCreate2Address(factory, salt, initCodeHash)
	if got != expected {
		t.Fatalf("PredictCreate2Address() = %s, want %s", got.Hex(), expected.Hex())
	}
}

func TestDeriveCreate2SaltIsDomainSeparated(t *testing.T) {
	salt, err := DeriveCreate2Salt(Create2SaltInput{
		ChainID:           56,
		AllocationID:      "wallet-42",
		DerivationVersion: "create2-v1",
	})
	if err != nil {
		t.Fatalf("DeriveCreate2Salt() error = %v", err)
	}

	if len(salt.Bytes()) != 32 {
		t.Fatalf("salt length = %d, want 32", len(salt.Bytes()))
	}
	if hex.EncodeToString(salt.Bytes()) == hex.EncodeToString([]byte("wallet-42")) {
		t.Fatal("salt should not be raw allocation ID bytes")
	}

	changedChain, err := DeriveCreate2Salt(Create2SaltInput{ChainID: 97, AllocationID: "wallet-42", DerivationVersion: "create2-v1"})
	if err != nil {
		t.Fatalf("DeriveCreate2Salt() changed chain error = %v", err)
	}
	changedVersion, err := DeriveCreate2Salt(Create2SaltInput{ChainID: 56, AllocationID: "wallet-42", DerivationVersion: "create2-v2"})
	if err != nil {
		t.Fatalf("DeriveCreate2Salt() changed version error = %v", err)
	}

	if salt == changedChain {
		t.Fatal("salt should change when chain ID changes")
	}
	if salt == changedVersion {
		t.Fatal("salt should change when derivation version changes")
	}
}

func TestDeriveCreate2SaltRejectsMissingDomainFields(t *testing.T) {
	_, err := DeriveCreate2Salt(Create2SaltInput{ChainID: 56, AllocationID: "wallet-42"})
	if err == nil {
		t.Fatal("expected missing derivation version error")
	}
}

func TestComputeForwarderInitCodeHashUsesBytecodeAndConstructorArgs(t *testing.T) {
	bytecode := "0x60016002"
	token := common.HexToAddress("0x55d398326f99059ff775485246999027b3197955")
	collector := common.HexToAddress("0x1111111111111111111111111111111111111111")

	addressType, err := abi.NewType("address", "", nil)
	if err != nil {
		t.Fatalf("create address ABI type: %v", err)
	}
	encodedArgs, err := abi.Arguments{{Type: addressType}, {Type: addressType}}.Pack(token, collector)
	if err != nil {
		t.Fatalf("pack constructor args: %v", err)
	}
	expected := gethcrypto.Keccak256Hash(append(common.FromHex(bytecode), encodedArgs...))

	got, err := ComputeForwarderInitCodeHash(bytecode, token, collector)
	if err != nil {
		t.Fatalf("ComputeForwarderInitCodeHash() error = %v", err)
	}
	if got != expected {
		t.Fatalf("hash = %s, want %s", got.Hex(), expected.Hex())
	}
}

func TestForwarderFactoryABIPacksDeployAndSweepWithSaltOnly(t *testing.T) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		t.Fatalf("factory ABI should parse: %v", err)
	}

	salt := common.HexToHash("0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

	data, err := PackDeployAndSweep(salt)
	if err != nil {
		t.Fatalf("PackDeployAndSweep() error = %v", err)
	}

	method := factoryABI.Methods["deployAndSweep"]
	if got, want := hex.EncodeToString(data[:4]), hex.EncodeToString(method.ID); got != want {
		t.Fatalf("method id = %s, want %s", got, want)
	}
	values, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		t.Fatalf("unpack deployAndSweep calldata: %v", err)
	}
	unpackedSalt, ok := values[0].([32]byte)
	if !ok {
		t.Fatalf("salt type = %T, want [32]byte", values[0])
	}
	if common.BytesToHash(unpackedSalt[:]) != salt {
		t.Fatalf("salt = %v, want %v", values[0], salt)
	}
	if len(values) != 1 {
		t.Fatalf("inputs = %d, want 1", len(values))
	}
}

func TestForwarderFactoryABIPacksPredictAddressWithSaltOnly(t *testing.T) {
	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		t.Fatalf("factory ABI should parse: %v", err)
	}

	salt := common.HexToHash("0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	data, err := PackPredictAddress(salt)
	if err != nil {
		t.Fatalf("PackPredictAddress() error = %v", err)
	}
	method := factoryABI.Methods["predictAddress"]
	if got, want := hex.EncodeToString(data[:4]), hex.EncodeToString(method.ID); got != want {
		t.Fatalf("method id = %s, want %s", got, want)
	}
	values, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		t.Fatalf("unpack predictAddress calldata: %v", err)
	}
	if len(values) != 1 {
		t.Fatalf("inputs = %d, want 1", len(values))
	}
}

func TestValidateCreate2SweepInputRejectsMissingMetadata(t *testing.T) {
	input := Create2SweepInput{
		FactoryAddress:   "0x1234567890abcdef1234567890abcdef12345678",
		WalletAddress:    "0x2222222222222222222222222222222222222222",
		Salt:             "",
		TokenAddress:     "0x55d398326f99059ff775485246999027b3197955",
		CollectorAddress: "0x3333333333333333333333333333333333333333",
	}

	_, err := NormalizeCreate2SweepInput(input)
	if err == nil {
		t.Fatal("expected missing salt error")
	}
}

func TestPackFactoryConstructorAppendsImmutableArgs(t *testing.T) {
	bytecode := "0x60016002"
	token := common.HexToAddress("0x55d398326f99059ff775485246999027b3197955")
	collector := common.HexToAddress("0x1111111111111111111111111111111111111111")
	operator := common.HexToAddress("0x2222222222222222222222222222222222222222")
	owner := common.HexToAddress("0x3333333333333333333333333333333333333333")

	factoryABI, err := abi.JSON(strings.NewReader(ForwarderFactoryABI))
	if err != nil {
		t.Fatalf("factory ABI should parse: %v", err)
	}
	constructorArgs, err := factoryABI.Pack("", token, collector, operator, owner)
	if err != nil {
		t.Fatalf("pack constructor: %v", err)
	}
	expected := "0x" + common.Bytes2Hex(append(common.FromHex(bytecode), constructorArgs...))

	got, err := PackFactoryConstructor(bytecode, token, collector, operator, owner)
	if err != nil {
		t.Fatalf("PackFactoryConstructor() error = %v", err)
	}
	if got != expected {
		t.Fatalf("constructor bytecode = %s, want %s", got, expected)
	}
}

func TestVerifyERC20TransferRequiresExpectedTokenFromToAndAmount(t *testing.T) {
	token := common.HexToAddress("0x55d398326f99059ff775485246999027b3197955")
	from := common.HexToAddress("0x1111111111111111111111111111111111111111")
	to := common.HexToAddress("0x2222222222222222222222222222222222222222")
	amount := big.NewInt(1_000_000_000_000_000_000)
	receipt := &types.Receipt{Logs: []*types.Log{{
		Address: token,
		Topics: []common.Hash{
			common.HexToHash(TransferEventSignature),
			common.BytesToHash(from.Bytes()),
			common.BytesToHash(to.Bytes()),
		},
		Data: amount.Bytes(),
	}}}

	if err := VerifyERC20Transfer(receipt, token, from, to, amount); err != nil {
		t.Fatalf("VerifyERC20Transfer() error = %v", err)
	}
	if err := VerifyERC20Transfer(receipt, token, from, common.HexToAddress("0x3333333333333333333333333333333333333333"), amount); err == nil {
		t.Fatal("expected wrong recipient to fail")
	}
}
