package indexer

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// migrateChainIDs moves the persisted state of any chain whose id was renamed, before
// the listeners read it. It returns an error rather than letting the indexer run on a
// split state.
func migrateChainIDs(ctx context.Context, rc *redis.Client, chains map[string]domain.Chain) error {
	for _, m := range domain.ApplicableMigrations(chains) {
		moved, err := persistence.MigrateChainID(ctx, rc, m.From, m.To)
		if err != nil {
			return fmt.Errorf("chain id migration %d -> %d: %w", m.From, m.To, err)
		}
		if moved > 0 {
			logger.Info("migrated chain state to new chain id", "from", m.From, "to", m.To, "keys", moved)
		}
	}
	return nil
}

// resetState clears every chain's cursor and pending events (nora indexer --reset).
func resetState(ctx context.Context, store ports.BlockStore, chains map[string]domain.Chain) {
	for name, chain := range chains {
		if err := store.ClearChainState(ctx, chain.ChainID); err != nil {
			logger.Error("failed to clear chain state", "chain", name, "error", err)
		} else {
			logger.Info("chain state cleared", "chain", name, "chain_id", chain.ChainID)
		}
	}
}
