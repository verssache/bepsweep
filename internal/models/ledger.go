package models

import (
	"math/big"
	"time"
)

// Ledger accounts. Every balance change is a pair of entries against these
// names, so liabilities can be derived instead of trusted.
const (
	AccountUserLiability = "user_liability"
	AccountRevenue       = "revenue"
	AccountReferral      = "referral_expense"
	AccountExternal      = "external_onchain"
)

// Ledger entry kinds.
const (
	EntryKindDeposit        = "deposit"
	EntryKindInvoicePayment = "invoice_payment"
	EntryKindReferralReward = "referral_reward"
	EntryKindServiceDebit   = "service_debit"
	EntryKindReversal       = "reversal"
	EntryKindAdjustment     = "adjustment"
)

// LedgerEntry is one half of a double-entry posting. Immutable once written.
type LedgerEntry struct {
	ID             int64
	Account        string
	TelegramID     int64
	DeltaWei       *big.Int // positive credit, negative debit
	Kind           string
	RefType        string
	RefID          string
	IdempotencyKey string
	Memo           string
	CreatedAt      time.Time
}

// TransferStatus is the lifecycle of an observed on-chain token transfer.
type TransferStatus string

const (
	TransferStatusDetected TransferStatus = "detected"
	TransferStatusDropped  TransferStatus = "dropped"
	TransferStatusCredited TransferStatus = "credited"
)

// ChainTransfer is a raw Transfer event captured by the ingest loop.
type ChainTransfer struct {
	ID          int64
	ChainID     int64
	BlockNumber uint64
	BlockHash   string
	TxHash      string
	LogIndex    uint32
	TxIndex     uint32
	Token       string
	FromAddress string
	ToAddress   string
	AmountWei   *big.Int
	Status      TransferStatus
	DetectedAt  time.Time
}

// InvoiceStatus is the payment lifecycle of an invoice/payment intent.
type InvoiceStatus string

const (
	InvoiceStatusPending   InvoiceStatus = "pending"
	InvoiceStatusPaid      InvoiceStatus = "paid"
	InvoiceStatusExpired   InvoiceStatus = "expired"
	InvoiceStatusCancelled InvoiceStatus = "cancelled"
)

// Invoice is a payment intent. AmountWei is what the customer must send;
// ReceivedWei accumulates confirmed deposits to PaymentAddress.
type Invoice struct {
	ID             int64
	ExternalID     string
	TelegramID     int64
	Description    string
	AmountWei      *big.Int
	ReceivedWei    *big.Int
	Status         InvoiceStatus
	PaymentAddress string
	Salt           string
	DerivationPath string
	ChainID        int64
	ExpiresAt      time.Time
	PaidAt         *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// RemainingWei is AmountWei - ReceivedWei, never below zero. Nil fields are
// treated as zero so a partially populated invoice can never panic a caller.
func (i *Invoice) RemainingWei() *big.Int {
	if i == nil {
		return big.NewInt(0)
	}
	remaining := new(big.Int)
	if i.AmountWei != nil {
		remaining.Set(i.AmountWei)
	}
	if i.ReceivedWei != nil {
		remaining.Sub(remaining, i.ReceivedWei)
	}
	if remaining.Sign() < 0 {
		return big.NewInt(0)
	}
	return remaining
}

// APIKey is a hashed merchant credential. The plaintext is returned once.
type APIKey struct {
	ID         int64
	Name       string
	KeyHash    string
	KeyPrefix  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// WebhookEndpoint is a merchant-configured delivery target.
type WebhookEndpoint struct {
	ID         int64
	URL        string
	Secret     string
	Active     bool
	CreatedAt  time.Time
	LastError  string
	FailureCnt int
}

// WebhookDelivery is one queued attempt-tracked webhook event.
type WebhookDelivery struct {
	ID             int64
	EndpointID     int64
	EventType      string
	Payload        []byte
	Attempts       int
	NextAttemptAt  time.Time
	LastStatusCode int
	LastError      string
	DeliveredAt    *time.Time
	CreatedAt      time.Time
}

const (
	WebhookEventInvoiceCreated = "invoice.created"
	WebhookEventInvoicePaid    = "invoice.paid"
	WebhookEventInvoiceExpired = "invoice.expired"
	WebhookEventDeposit        = "deposit.confirmed"
)

// ReconciliationRun records one liability snapshot.
type ReconciliationRun struct {
	ID               int64
	LiabilityWei     *big.Int
	CollectorWei     *big.Int
	UnprocessedWei   *big.Int
	DifferenceWei    *big.Int
	CollectorAddress string
	Healthy          bool
	CreatedAt        time.Time
}
