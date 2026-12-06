package models

import (
	"math/big"
	"time"
)

// Deposit is the user-facing projection of a confirmed inbound token transfer
// that was routed to a deposit address or an invoice.
type Deposit struct {
	ID          int64
	TelegramID  int64
	TransferID  int64
	InvoiceID   int64 // 0 when this is a plain balance top-up
	TxHash      string
	LogIndex    uint32
	FromAddress string
	ToAddress   string
	AmountWei   *big.Int
	Token       string
	BlockNumber uint64
	BlockHash   string
	Status      TransferStatus
	MessageID   int
	ConfirmedAt *time.Time
	CreatedAt   time.Time
}

// Sweep is one CREATE2 deployAndSweep transaction tracked to settlement.
type Sweep struct {
	ID            int64
	TelegramID    int64
	WalletID      int64
	WalletAddress string
	Collector     string
	TxHash        string
	Salt          string
	AmountWei     *big.Int
	Status        SweepStatus
	Attempts      int
	LastError     string
	BlockNumber   uint64
	ConfirmedAt   *time.Time
	CreatedAt     time.Time
}

type SweepStatus string

const (
	SweepStatusPending   SweepStatus = "pending"
	SweepStatusConfirmed SweepStatus = "confirmed"
	SweepStatusFailed    SweepStatus = "failed"
	SweepStatusSkipped   SweepStatus = "skipped"
)

// Referral is a recorded referrer/referee link with a vesting reward.
type Referral struct {
	ID                 int64
	ReferrerTelegramID int64
	RefereeTelegramID  int64
	RewardWei          *big.Int
	RewardPaid         bool
	RewardPaidAt       *time.Time
	CreatedAt          time.Time
}

func NewReferral(referrerID, refereeID int64, rewardWei *big.Int) *Referral {
	return &Referral{
		ReferrerTelegramID: referrerID,
		RefereeTelegramID:  refereeID,
		RewardWei:          rewardWei,
		CreatedAt:          time.Now(),
	}
}
