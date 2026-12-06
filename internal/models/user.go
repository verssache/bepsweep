package models

import (
	"math/big"
	"time"
)

// User is a Telegram identity with a ledger-backed balance.
//
// BalanceWei is a cached projection of the user's ledger account. It is never
// written directly: every change goes through the ledger so the sum of entries
// is always the source of truth.
type User struct {
	ID                    int64
	TelegramID            int64
	Username              string
	FirstName             string
	LastName              string
	ReferralCode          string
	ReferredBy            int64
	ReferralRewardClaimed bool
	IsAdmin               bool
	BalanceWei            *big.Int
	WalletIndex           uint32
	CreatedAt             time.Time
	UpdatedAt             time.Time
	LastActiveAt          time.Time
}

func NewUser(telegramID int64, username, firstName, lastName, referralCode string, walletIndex uint32) *User {
	now := time.Now()
	return &User{
		TelegramID:   telegramID,
		Username:     username,
		FirstName:    firstName,
		LastName:     lastName,
		ReferralCode: referralCode,
		BalanceWei:   big.NewInt(0),
		WalletIndex:  walletIndex,
		CreatedAt:    now,
		UpdatedAt:    now,
		LastActiveAt: now,
	}
}
