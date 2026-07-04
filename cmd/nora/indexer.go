package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	httpsrv "github.com/LoopRail/nora/internal/infrastructure/http"
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	"github.com/spf13/cobra"
)

func (a *App) newIndexerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "indexer",
		Short: "Run the multi-chain deposit indexer",
		RunE:  a.runIndexer,
	}
	return cmd
}

func (a *App) runIndexer(_ *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	store := persistence.NewMemoryStore()
	registry := persistence.NewMemoryAddressRegistry()
	pub := pubsub.NewChannelPublisher(1000)

	// Health server
	var healthWg sync.WaitGroup
	healthWg.Add(1)
	go func() {
		defer healthWg.Done()
		h := httpsrv.NewHealthServer(a.Config.Indexer.HealthAddr, store)
		if err := h.Start(ctx); err != nil {
			logger.Error("health server exited", "error", err)
		}
	}()

	// Event processor
	var processorWg sync.WaitGroup
	processorWg.Add(1)
	go func() {
		defer processorWg.Done()
		for event := range pub.C() {
			if event.Status == consts.StatusPending {
				logger.Info("transfer detected (pending)",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
				)
			} else {
				logger.Info("transfer confirmed",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
				)
			}
		}
		logger.Info("event processor shutting down")
	}()

	// Chain indexers
	var indexersWg sync.WaitGroup
	for name, chain := range a.Config.Chain.Chains {
		ci, err := application.NewChainIndexer(ctx, name, chain, registry, pub, store)
		if err != nil {
			logger.Error("failed to create indexer", "chain", name, "error", err)
			continue
		}

		indexersWg.Add(1)
		go func(n string) {
			defer indexersWg.Done()
			logger.Info("starting chain indexer", "chain", n)
			ci.Start()
			logger.Info("chain indexer stopped", "chain", n)
		}(name)

		if chain.NetworkType == domain.EVM {
			ct := application.NewConfirmationTracker(chain, store, pub)
			indexersWg.Add(1)
			go func(n string) {
				defer indexersWg.Done()
				logger.Info("starting confirmation tracker", "chain", n)
				if err := ct.Start(ctx); err != nil {
					logger.Error("confirmation tracker exited", "chain", n, "error", err)
				}
				logger.Info("confirmation tracker stopped", "chain", n)
			}(name)
		}
	}

	<-ctx.Done()
	logger.Info("shutdown signal received, waiting for workers to stop")
	stop()
	indexersWg.Wait()
	pub.Close()
	processorWg.Wait()
	healthWg.Wait()
	logger.Info("indexer shutdown complete")
	return nil
}
