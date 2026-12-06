package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	appcrypto "github.com/verssache/bepsweep/internal/crypto"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/joho/godotenv"
)

type jsonArtifact struct {
	Bytecode string `json:"bytecode"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "deploy factory failed: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	dryRun := flag.Bool("dry-run", false, "print derived values without broadcasting deployment")
	flag.Parse()

	_ = godotenv.Load()

	rpcURL := strings.TrimSpace(os.Getenv("BSC_NODE_HTTP_URL"))
	if rpcURL == "" {
		return errors.New("BSC_NODE_HTTP_URL is required")
	}
	chainID, err := readChainID()
	if err != nil {
		return err
	}
	operatorKey, err := readPrivateKey("CREATE2_OPERATOR_PRIVATE_KEY")
	if err != nil {
		return err
	}
	token, err := readAddress("BSC_USDT_CONTRACT")
	if err != nil {
		return err
	}
	collector, err := readAddress("CREATE2_COLLECTOR_ADDRESS")
	if err != nil {
		return err
	}
	operator, err := readAddress("CREATE2_OPERATOR_ADDRESS")
	if err != nil {
		return err
	}
	// Owner defaults to the operator on first deploy; for production, set
	// CREATE2_OWNER_ADDRESS to a multisig so operator rotation is controlled
	// by a key that never signs sweep transactions.
	owner := operator
	if ownerHex := strings.TrimSpace(os.Getenv("CREATE2_OWNER_ADDRESS")); ownerHex != "" {
		if !common.IsHexAddress(ownerHex) {
			return errors.New("CREATE2_OWNER_ADDRESS must be a hex address")
		}
		owner = common.HexToAddress(ownerHex)
	}
	deployer := gethcrypto.PubkeyToAddress(operatorKey.PublicKey)
	if deployer != operator {
		return fmt.Errorf("CREATE2_OPERATOR_PRIVATE_KEY derives %s, but CREATE2_OPERATOR_ADDRESS is %s", deployer.Hex(), operator.Hex())
	}

	factoryBytecode, err := readContractBytecode("ForwarderFactory")
	if err != nil {
		return err
	}
	forwarderBytecode, err := readContractBytecode("Forwarder")
	if err != nil {
		return err
	}
	initCodeHash, err := appcrypto.ComputeForwarderInitCodeHash(forwarderBytecode, token, collector)
	if err != nil {
		return err
	}
	factoryDeploymentBytecode, err := appcrypto.PackFactoryConstructor(factoryBytecode, token, collector, operator, owner)
	if err != nil {
		return err
	}

	fmt.Printf("Deployer: %s\n", deployer.Hex())
	fmt.Printf("Factory token: %s\n", token.Hex())
	fmt.Printf("Factory collector: %s\n", collector.Hex())
	fmt.Printf("Factory operator: %s\n", operator.Hex())
	fmt.Printf("Factory owner:    %s\n", owner.Hex())
	fmt.Printf("CREATE2_INIT_CODE_HASH=%s\n", initCodeHash.Hex())

	if *dryRun {
		fmt.Println("Dry run only; deployment not broadcast.")
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	client, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return fmt.Errorf("connect RPC: %w", err)
	}
	defer client.Close()

	tx, contractAddress, err := deployFactory(ctx, client, chainID, operatorKey, factoryDeploymentBytecode)
	if err != nil {
		return err
	}

	fmt.Printf("Deployment tx: %s\n", tx.Hash().Hex())
	fmt.Println("Waiting for deployment receipt...")
	receipt, err := waitReceipt(ctx, client, tx.Hash())
	if err != nil {
		return err
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return fmt.Errorf("deployment transaction failed with status %d", receipt.Status)
	}

	fmt.Printf("CREATE2_FACTORY_ADDRESS=%s\n", contractAddress.Hex())
	fmt.Println("\nAdd/update these values in .env:")
	fmt.Printf("CREATE2_FACTORY_ADDRESS=%s\n", contractAddress.Hex())
	fmt.Printf("CREATE2_INIT_CODE_HASH=%s\n", initCodeHash.Hex())
	return nil
}

func readContractBytecode(contractName string) (string, error) {
	if bytecode, err := readSolcjsBin(contractName); err == nil {
		return bytecode, nil
	}
	return readJSONArtifactBytecode(filepath.Join("contracts", "artifacts", contractName+".json"))
}

func readSolcjsBin(contractName string) (string, error) {
	path := filepath.Join("contracts", "artifacts", contractName+".bin")
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("no compiled bin found for %s: %w", contractName, err)
	}
	return requireBytecode(strings.TrimSpace(string(data)), path)
}

func readJSONArtifactBytecode(path string) (string, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var artifact jsonArtifact
	if err := json.Unmarshal(data, &artifact); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	return requireBytecode(artifact.Bytecode, path)
}

func requireBytecode(bytecode string, source string) (string, error) {
	bytecode = strings.TrimSpace(bytecode)
	if bytecode == "" || bytecode == "0x" {
		return "", fmt.Errorf("%s has empty bytecode", source)
	}
	if !strings.HasPrefix(bytecode, "0x") {
		bytecode = "0x" + bytecode
	}
	if len(common.FromHex(bytecode)) == 0 {
		return "", fmt.Errorf("%s has invalid bytecode", source)
	}
	return bytecode, nil
}

func readChainID() (*big.Int, error) {
	value := strings.TrimSpace(os.Getenv("BSC_CHAIN_ID"))
	if value == "" {
		value = "56"
	}
	chainID, err := strconv.ParseInt(value, 10, 64)
	if err != nil || chainID <= 0 {
		return nil, errors.New("BSC_CHAIN_ID must be a positive integer")
	}
	return big.NewInt(chainID), nil
}

func readPrivateKey(name string) (*ecdsa.PrivateKey, error) {
	value := strings.TrimPrefix(strings.TrimSpace(os.Getenv(name)), "0x")
	if value == "" {
		return nil, fmt.Errorf("%s is required", name)
	}
	privateKey, err := gethcrypto.HexToECDSA(value)
	if err != nil {
		return nil, fmt.Errorf("%s is invalid: %w", name, err)
	}
	return privateKey, nil
}

func readAddress(name string) (common.Address, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if !common.IsHexAddress(value) {
		return common.Address{}, fmt.Errorf("%s must be a hex address", name)
	}
	return common.HexToAddress(value), nil
}

func deployFactory(ctx context.Context, client *ethclient.Client, chainID *big.Int, privateKey *ecdsa.PrivateKey, bytecodeHex string) (*types.Transaction, common.Address, error) {
	from := gethcrypto.PubkeyToAddress(privateKey.PublicKey)
	nonce, err := client.PendingNonceAt(ctx, from)
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("get nonce: %w", err)
	}
	bytecode := common.FromHex(bytecodeHex)
	gasPrice, err := client.SuggestGasPrice(ctx)
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("suggest gas price: %w", err)
	}
	gasLimit, err := client.EstimateGas(ctx, ethereum.CallMsg{From: from, Data: bytecode})
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("estimate factory deployment gas: %w", err)
	}
	gasLimit = gasLimit + gasLimit/5 + 50000

	tx := types.NewContractCreation(nonce, big.NewInt(0), gasLimit, gasPrice, bytecode)
	signedTx, err := types.SignTx(tx, types.NewEIP155Signer(chainID), privateKey)
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("sign deployment tx: %w", err)
	}
	if err := client.SendTransaction(ctx, signedTx); err != nil {
		return nil, common.Address{}, fmt.Errorf("send deployment tx: %w", err)
	}
	return signedTx, gethcrypto.CreateAddress(from, nonce), nil
}

func waitReceipt(ctx context.Context, client *ethclient.Client, txHash common.Hash) (*types.Receipt, error) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		receipt, err := client.TransactionReceipt(ctx, txHash)
		if err == nil {
			return receipt, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for receipt timed out: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
