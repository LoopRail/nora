package application

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// WatchListSyncer keeps the indexer's address registry in step with the database. The
// database is the source of truth for which addresses are ours; the registry is what the
// indexer reads. It only adds: addresses someone registered by hand (`nora watch`) are
// left alone, and removal is done explicitly when a wallet is retired or a chain disabled.
type WatchListSyncer struct {
	wallets  ports.WalletRepository
	registry ports.AddressRegistry
	chains   map[string]domain.Chain
}

func NewWatchListSyncer(wallets ports.WalletRepository, registry ports.AddressRegistry, chains map[string]domain.Chain) *WatchListSyncer {
	return &WatchListSyncer{wallets: wallets, registry: registry, chains: chains}
}

// Sync adds every address that should be watched, on every configured chain, and returns
// how many it added. A failure on one chain does not stop the others; the errors are joined.
func (s *WatchListSyncer) Sync(ctx context.Context) (int, error) {
	names := make([]string, 0, len(s.chains))
	for n := range s.chains {
		names = append(names, n)
	}
	sort.Strings(names)

	added := 0
	var errs []error
	for _, name := range names {
		chain := s.chains[name]
		want, err := s.wallets.WatchAddresses(ctx, chain.ChainID)
		if err != nil {
			errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
			continue
		}
		for _, addr := range want {
			has, err := s.registry.HasAddress(ctx, chain.ChainID, addr)
			if err != nil {
				errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
				break
			}
			if has {
				continue
			}
			if err := s.registry.AddAddress(ctx, chain.ChainID, addr); err != nil {
				errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
				break
			}
			added++
		}
	}
	return added, errors.Join(errs...)
}

// Run syncs now and then every interval until ctx ends, logging what it did. It is meant
// for the indexer: it repairs a registry write that failed, and picks up wallets that another
// process (the API) created.
func (s *WatchListSyncer) Run(ctx context.Context, interval time.Duration) {
	tick := func() {
		added, err := s.Sync(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			logger.Error("watch list sync failed", "added", added, "error", err)
		case added > 0:
			logger.Info("watch list sync added addresses", "added", added)
		}
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
