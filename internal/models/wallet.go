package models

import "time"

// Wallet is a CREATE2 deposit address. The address is counterfactual: it has no
// code until its first sweep, so receiving USDT needs no per-user gas funding.
type Wallet struct {
	ID                int64
	TelegramID        int64
	Address           string
	AddressType       string
	DerivationPath    string
	DerivationIndex   uint32
	Salt              string
	ChainID           int64
	FactoryAddress    string
	InitCodeHash      string
	DerivationVersion string
	DeployedAt        *time.Time
	DeploymentTxHash  string
	CreatedAt         time.Time
}

// WalletSource distinguishes the personal per-user wallet from the throwaway
// per-invoice address.
const (
	WalletSourceUser    = "user"
	WalletSourceInvoice = "invoice"
)

type Create2WalletInput struct {
	TelegramID        int64
	Address           string
	Salt              string
	ChainID           int64
	FactoryAddress    string
	InitCodeHash      string
	DerivationVersion string
	DerivationIndex   uint32
	AllocationID      string
	Source            string
}

func NewCreate2Wallet(input Create2WalletInput) *Wallet {
	source := input.Source
	if source == "" {
		source = WalletSourceUser
	}
	return &Wallet{
		TelegramID:        input.TelegramID,
		Address:           input.Address,
		AddressType:       source,
		DerivationPath:    input.AllocationID,
		DerivationIndex:   input.DerivationIndex,
		Salt:              input.Salt,
		ChainID:           input.ChainID,
		FactoryAddress:    input.FactoryAddress,
		InitCodeHash:      input.InitCodeHash,
		DerivationVersion: input.DerivationVersion,
		CreatedAt:         time.Now(),
	}
}

// IsCreate2 reports whether the wallet uses the CREATE2 forwarder derivation.
func (w *Wallet) IsCreate2() bool {
	return w != nil && w.AddressType != ""
}
