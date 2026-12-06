package models

import "time"

// SystemState holds singleton rows keyed by id.
type SystemState struct {
	ID                   string
	NextDerivationIndex  uint32
	LastSweepAt          time.Time
	TotalSweptWei        string
	LastProcessedBlock   uint64
	SweepScheduleEnabled bool
}

const (
	SystemStateWalletCounter   = "wallet_counter"
	SystemStateProcessedBlocks = "processed_blocks"
)
