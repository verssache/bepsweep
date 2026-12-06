package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/verssache/bepsweep/internal/config"
	"github.com/verssache/bepsweep/internal/crypto"
	"github.com/verssache/bepsweep/internal/database/repositories"
	"github.com/verssache/bepsweep/internal/models"

	"github.com/ethereum/go-ethereum/common"
	"go.uber.org/zap"
)

var (
	ErrWalletAlreadyExists = errors.New("wallet already exists for this user")
	ErrWalletNotFound      = errors.New("wallet not found")
)

// WalletService allocates and resolves deposit addresses. A user's personal
// wallet is created once and must always exist afterwards; invoices get their
// own throwaway address so amounts never collide.
type WalletService struct {
	walletRepo *repositories.WalletRepository
	systemRepo *repositories.SystemRepository
	provider   AddressProvider
	logger     *zap.Logger
}

// AddressProvider turns (allocation id, index) into a counterfactual CREATE2
// wallet. Kept as an interface so allocation is testable without a node.
type AddressProvider interface {
	Allocate(ctx context.Context, telegramID int64, index uint32, allocationID, source string) (*models.Wallet, error)
}

func NewWalletService(walletRepo *repositories.WalletRepository, systemRepo *repositories.SystemRepository, provider AddressProvider, logger *zap.Logger) *WalletService {
	return &WalletService{walletRepo: walletRepo, systemRepo: systemRepo, provider: provider, logger: logger}
}

// EnsureUserWallet is idempotent and always returns a personal wallet.
func (s *WalletService) EnsureUserWallet(ctx context.Context, telegramID int64, walletIndex uint32) (*models.Wallet, error) {
	existing, err := s.walletRepo.GetUserWallet(ctx, telegramID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	wallet, err := s.provider.Allocate(ctx, telegramID, walletIndex, fmt.Sprintf("user:%d", telegramID), models.WalletSourceUser)
	if err != nil {
		return nil, err
	}
	if err := s.walletRepo.Create(ctx, wallet); err != nil {
		return nil, err
	}
	s.logger.Info("Wallet created for user",
		zap.Int64("telegram_id", telegramID),
		zap.String("address", wallet.Address),
		zap.Uint32("index", walletIndex))
	return wallet, nil
}

// AllocateInvoiceAddress reserves a fresh address for a payment intent.
func (s *WalletService) AllocateInvoiceAddress(ctx context.Context, telegramID int64) (*models.Wallet, error) {
	index, err := s.systemRepo.GetNextWalletIndex(ctx)
	if err != nil {
		return nil, err
	}
	allocationID := fmt.Sprintf("invoice:%d", index)
	return s.provider.Allocate(ctx, telegramID, index, allocationID, models.WalletSourceInvoice)
}

func (s *WalletService) GetUserWallet(ctx context.Context, telegramID int64) (*models.Wallet, error) {
	wallet, err := s.walletRepo.GetUserWallet(ctx, telegramID)
	if err != nil {
		return nil, err
	}
	if wallet == nil {
		return nil, ErrWalletNotFound
	}
	return wallet, nil
}

// Create2AddressProvider predicts addresses with the same derivation the factory
// will produce, so a deposit address exists before any gas is spent.
type Create2AddressProvider struct {
	cfg     config.Create2Config
	chainID int64
}

func NewCreate2AddressProvider(cfg config.Create2Config, chainID int64) *Create2AddressProvider {
	return &Create2AddressProvider{cfg: cfg, chainID: chainID}
}

func (p *Create2AddressProvider) Allocate(ctx context.Context, telegramID int64, index uint32, allocationID, source string) (*models.Wallet, error) {
	_ = ctx
	salt, err := crypto.DeriveCreate2Salt(crypto.Create2SaltInput{
		ChainID:           p.chainID,
		AllocationID:      allocationID,
		DerivationVersion: p.cfg.DerivationVersion,
	})
	if err != nil {
		return nil, err
	}

	factory := common.HexToAddress(p.cfg.FactoryAddress)
	initCodeHash := common.HexToHash(p.cfg.InitCodeHash)
	address := crypto.PredictCreate2Address(factory, salt, initCodeHash)

	return models.NewCreate2Wallet(models.Create2WalletInput{
		TelegramID:        telegramID,
		Address:           address.Hex(),
		Salt:              salt.Hex(),
		ChainID:           p.chainID,
		FactoryAddress:    factory.Hex(),
		InitCodeHash:      initCodeHash.Hex(),
		DerivationVersion: p.cfg.DerivationVersion,
		DerivationIndex:   index,
		AllocationID:      allocationID,
		Source:            source,
	}), nil
}
