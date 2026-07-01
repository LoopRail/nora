package ports

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

// Store persists indexer state across restarts.
type Store interface {
	// LoadLastBlock returns the last successfully processed block for a chain.
	// Returns 0 if no state exists (first run).
	LoadLastBlock(ctx context.Context, chainID int64) (uint64, error)

	// SaveLastBlock persists the last processed block for a chain.
	SaveLastBlock(ctx context.Context, chainID int64, block uint64) error

	// SavePending stores an event that has not yet reached finality.
	SavePending(ctx context.Context, chainID int64, event domain.TransferEvent) error

	// LoadPending returns all unconfirmed events for a chain.
	LoadPending(ctx context.Context, chainID int64) ([]domain.TransferEvent, error)

	// DeletePending removes an event from the pending set (confirmed or reorged).
	DeletePending(ctx context.Context, chainID int64, txHash string) error
}
