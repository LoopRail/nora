package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	httpsrv "github.com/LoopRail/nora/internal/infrastructure/http"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	"github.com/LoopRail/nora/pkg/grafana"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/loki"
	"github.com/LoopRail/nora/pkg/sentry"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/spf13/cobra"
)

func (a *App) newIndexerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "indexer",
		Short: "Run the multi-chain deposit indexer",
		Run:   a.runIndexer,
	}
	return cmd
}

func (a *App) runIndexer(_ *cobra.Command, _ []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	flushSentry := sentry.Init(a.Config.Observability.Sentry)
	defer flushSentry()

	// Connect Loki writer if configured
	if a.Config.Observability.Loki.Enabled && a.Config.Observability.Loki.URL != "" {
		lokiWriter := loki.NewWriter(a.Config.Observability.Loki.URL, "nora-indexer")
		if lokiWriter != nil {
			logger.SetGlobal(logger.New(logger.Config{
				Level:   logger.LevelInfo,
				Writers: []io.Writer{os.Stdout, lokiWriter},
				JSON:    true,
			}))
			defer lokiWriter.Close()
			logger.Info("loki writer connected", "url", a.Config.Observability.Loki.URL)
		}
	}

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	// Push Grafana dashboard (auto-generated from chain config)
	if a.Config.Observability.Grafana.Enabled {
		gf := grafana.NewClient(a.Config.Observability.Grafana)
		if err := gf.PushDashboard(a.Config.Chain.Chains); err != nil {
			logger.Warn("grafana dashboard push failed (non-fatal)", "error", err)
		}
	}

	if a.redisClient == nil {
		logger.Error("redis not available, indexer requires redis")
		return
	}

	var wg sync.WaitGroup

	store := persistence.NewRedisBlockStore(a.redisClient)
	registry := persistence.NewRedisAddressStore(a.redisClient)
	pub := pubsub.NewChannelPublisher(1000)
	status := httpsrv.NewStatusRegistry()

	logger.Info("using redis persistence")

	// Health server
	startHealthServer(&wg, ctx, a.Config.Indexer.HealthAddr, store, status)

	// Event processor
	startEventProcessor(&wg, pub)

	// Per-chain indexers + confirmation trackers
	for name, chain := range a.Config.Chain.Chains {
		chain.Name = name
		a.Config.Chain.Chains[name] = chain
		status.Register(name, chain.ChainID, string(chain.NetworkType))
		startChainIndexer(&wg, ctx, name, chain, registry, pub, store, status)

		if chain.NetworkType == domain.EVM {
			startConfirmationTracker(&wg, ctx, name, chain, store, pub)
		}
	}

	<-ctx.Done()
	logger.Info("shutdown signal received, waiting for workers to stop")
	stop()
	pub.Close()
	wg.Wait()
	logger.Info("indexer shutdown complete")
}

func startHealthServer(wg *sync.WaitGroup, ctx context.Context, addr string, store ports.BlockStore, status *httpsrv.StatusRegistry) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		h := httpsrv.NewHealthServer(addr, store, status)
		if err := h.Start(ctx); err != nil {
			logger.Error("health server exited", "error", err)
		}
	}()
}

func startEventProcessor(wg *sync.WaitGroup, pub *pubsub.ChannelPublisher) {
	wg.Add(1)
	go func() {
		defer wg.Done()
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
}

func startChainIndexer(wg *sync.WaitGroup, ctx context.Context, name string, chain config.ChainConfig, registry ports.AddressRegistry, pub *pubsub.ChannelPublisher, store ports.BlockStore, status *httpsrv.StatusRegistry) {
	ci, err := application.NewChainIndexer(ctx, name, chain, registry, pub, store, status)
	if err != nil {
		logger.Error("failed to create indexer", "chain", name, "error", err)
		sentry.CaptureTransferError(name, chain.ChainID, err)
		status.SetError(chain.ChainID, err.Error())
		return
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		status.SetRunning(chain.ChainID)
		logger.Info("starting chain indexer", "chain", name)
		ci.Start()
		status.SetStopped(chain.ChainID)
		logger.Info("chain indexer stopped", "chain", name)
	}()
}

func startConfirmationTracker(wg *sync.WaitGroup, ctx context.Context, name string, chain config.ChainConfig, store ports.BlockStore, pub *pubsub.ChannelPublisher) {
	ct := application.NewConfirmationTracker(chain, store, pub)
	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting confirmation tracker", "chain", name)
		if err := ct.Start(ctx); err != nil {
			logger.Error("confirmation tracker exited", "chain", name, "error", err)
		}
		logger.Info("confirmation tracker stopped", "chain", name)
	}()
}
