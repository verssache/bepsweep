package repositories

import (
	"context"
	"errors"

	"github.com/verssache/bepsweep/internal/models"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WalletRepository stores deposit addresses: one personal wallet per user plus
// throwaway per-invoice addresses.
type WalletRepository struct {
	pool *pgxpool.Pool
}

func NewWalletRepository(pool *pgxpool.Pool) *WalletRepository {
	return &WalletRepository{pool: pool}
}

func (r *WalletRepository) Create(ctx context.Context, wallet *models.Wallet) error {
	wallet.Address = NormalizeAddress(wallet.Address)
	return r.pool.QueryRow(ctx, `
		INSERT INTO wallets (
			telegram_id, address, address_type, derivation_path, derivation_index, salt,
			chain_id, factory_address, init_code_hash, derivation_version, deployed_at,
			deployment_tx_hash, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (address) DO NOTHING
		RETURNING id`,
		wallet.TelegramID, wallet.Address, wallet.AddressType, wallet.DerivationPath, wallet.DerivationIndex,
		wallet.Salt, wallet.ChainID, wallet.FactoryAddress, wallet.InitCodeHash, wallet.DerivationVersion,
		wallet.DeployedAt, wallet.DeploymentTxHash, wallet.CreatedAt,
	).Scan(&wallet.ID)
}

// GetUserWallet returns only the personal wallet for a user.
func (r *WalletRepository) GetUserWallet(ctx context.Context, telegramID int64) (*models.Wallet, error) {
	return scanWallet(r.pool.QueryRow(ctx, selectWalletSQL()+` WHERE telegram_id = $1 AND address_type = $2`, telegramID, models.WalletSourceUser))
}

func (r *WalletRepository) GetByAddress(ctx context.Context, address string) (*models.Wallet, error) {
	return scanWallet(r.pool.QueryRow(ctx, selectWalletSQL()+` WHERE address = $1`, NormalizeAddress(address)))
}

// GetAllCreate2 returns every CREATE2 address the sweeper must visit.
func (r *WalletRepository) GetAllCreate2(ctx context.Context) ([]*models.Wallet, error) {
	rows, err := r.pool.Query(ctx, selectWalletSQL()+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	wallets := make([]*models.Wallet, 0)
	for rows.Next() {
		wallet, err := scanWallet(rows)
		if err != nil {
			return nil, err
		}
		wallets = append(wallets, wallet)
	}
	return wallets, rows.Err()
}

func (r *WalletRepository) ExistsByTelegramID(ctx context.Context, telegramID int64) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wallets WHERE telegram_id = $1 AND address_type = $2)`, telegramID, models.WalletSourceUser).Scan(&exists)
	return exists, err
}

// AddressToTelegramIDMap covers personal wallets only.
func (r *WalletRepository) AddressToTelegramIDMap(ctx context.Context) (map[string]int64, error) {
	rows, err := r.pool.Query(ctx, `SELECT address, telegram_id FROM wallets WHERE address_type = $1`, models.WalletSourceUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]int64)
	for rows.Next() {
		var address string
		var telegramID int64
		if err := rows.Scan(&address, &telegramID); err != nil {
			return nil, err
		}
		result[NormalizeAddress(address)] = telegramID
	}
	return result, rows.Err()
}

// MarkDeployed records the first sweep transaction for an address.
func (r *WalletRepository) MarkDeployed(ctx context.Context, address, txHash string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE wallets SET deployed_at = COALESCE(deployed_at, now()), deployment_tx_hash = $1
		WHERE address = $2`, txHash, NormalizeAddress(address))
	return err
}

func scanWallet(row pgx.Row) (*models.Wallet, error) {
	var wallet models.Wallet
	err := row.Scan(
		&wallet.ID, &wallet.TelegramID, &wallet.Address, &wallet.AddressType, &wallet.DerivationPath,
		&wallet.DerivationIndex, &wallet.Salt, &wallet.ChainID, &wallet.FactoryAddress,
		&wallet.InitCodeHash, &wallet.DerivationVersion, &wallet.DeployedAt,
		&wallet.DeploymentTxHash, &wallet.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	wallet.Address = NormalizeAddress(wallet.Address)
	return &wallet, nil
}

func selectWalletSQL() string {
	return `SELECT id, telegram_id, address, address_type, derivation_path, derivation_index, salt,
	chain_id, factory_address, init_code_hash, derivation_version, deployed_at, deployment_tx_hash,
	created_at FROM wallets`
}

// UnsweptDepositAddresses returns deposit addresses that received a credited
// deposit but were never swept, so their funds still count as assets.
func (r *WalletRepository) UnsweptDepositAddresses(ctx context.Context, limit int) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT w.address
		FROM wallets w
		JOIN deposits d ON d.to_address = w.address
		WHERE w.deployed_at IS NULL AND d.status = $1
		LIMIT $2`, models.TransferStatusCredited, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, rows.Err()
}
