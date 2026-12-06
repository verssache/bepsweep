package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

const backupFile = "system_state_backup.json"

type systemState struct {
	ID                   string     `json:"id"`
	NextDerivationIndex  uint32     `json:"next_derivation_index"`
	LastSweepAt          *time.Time `json:"last_sweep_at,omitempty"`
	TotalSweptWei        string     `json:"total_swept_wei"`
	LastProcessedBlock   uint64     `json:"last_processed_block"`
	SweepScheduleEnabled bool       `json:"sweep_schedule_enabled"`
}

func main() {
	if err := godotenv.Load(); err != nil {
		fmt.Println("Warning: .env file not found, using environment variables")
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		fmt.Println("Error: DATABASE_URL must be set")
		os.Exit(1)
	}

	if len(os.Args) < 2 {
		fmt.Println("Usage: go run seed_restore.go <command>")
		fmt.Println("Commands: backup, restore")
		return
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	switch os.Args[1] {
	case "backup":
		backup(ctx, pool)
	case "restore":
		restore(ctx, pool)
	default:
		fmt.Println("Unknown command:", os.Args[1])
	}
}

func backup(ctx context.Context, pool *pgxpool.Pool) {
	rows, err := pool.Query(ctx, `SELECT id, next_derivation_index, last_sweep_at, total_swept_wei::text, last_processed_block, sweep_schedule_enabled FROM system_state ORDER BY id`)
	if err != nil {
		panic(err)
	}
	defer rows.Close()

	states := make([]systemState, 0)
	for rows.Next() {
		var state systemState
		if err := rows.Scan(&state.ID, &state.NextDerivationIndex, &state.LastSweepAt, &state.TotalSweptWei, &state.LastProcessedBlock, &state.SweepScheduleEnabled); err != nil {
			panic(err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		panic(err)
	}

	data, err := json.MarshalIndent(states, "", "  ")
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(backupFile, data, 0600); err != nil {
		panic(err)
	}
	fmt.Println("Backup successful")
}

func restore(ctx context.Context, pool *pgxpool.Pool) {
	data, err := os.ReadFile(backupFile)
	if err != nil {
		panic(err)
	}

	var states []systemState
	if err := json.Unmarshal(data, &states); err != nil {
		panic(err)
	}

	for _, state := range states {
		_, err := pool.Exec(ctx, `
			INSERT INTO system_state (id, next_derivation_index, last_sweep_at, total_swept_wei, last_processed_block, sweep_schedule_enabled)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (id) DO UPDATE SET
				next_derivation_index = EXCLUDED.next_derivation_index,
				last_sweep_at = EXCLUDED.last_sweep_at,
				total_swept_wei = EXCLUDED.total_swept_wei,
				last_processed_block = EXCLUDED.last_processed_block,
				sweep_schedule_enabled = EXCLUDED.sweep_schedule_enabled`, state.ID, state.NextDerivationIndex, state.LastSweepAt, state.TotalSweptWei, state.LastProcessedBlock, state.SweepScheduleEnabled)
		if err != nil {
			panic(err)
		}
	}
	fmt.Println("Restore successful")
}
