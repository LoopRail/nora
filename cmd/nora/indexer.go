package main

import (
	"context"
	"fmt"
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
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/grafana"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/loki"
	"github.com/LoopRail/nora/pkg/sentry"
	"github.com/spf13/cobra"
)

func (a *App) newIndexerCmd() *cobra.Command {
	var reset bool
	cmd := &cobra.Command{
		Use:   "indexer",
		Short: "Run the multi-chain deposit indexer",
		Run:   a.runIndexer,
	}
	cmd.Flags().BoolVar(&reset, "reset", false, "clear all chain state and re-index from scratch")
	a.indexerReset = &reset
	return cmd
}

func (a *App) runIndexer(cmd *cobra.Command, _ []string) {
	// Honour a caller-supplied context (ExecuteContext) so the command can be
	// driven and stopped programmatically; signals still stop it.
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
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
				JSON:    a.Config.Indexer.LogJSON,
			}))
			defer lokiWriter.Close()
			logger.Info("loki writer connected", "url", a.Config.Observability.Loki.URL)
		}
	}

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	// Log all configured services and their addresses
	logger.Info("services starting",
		"health_server", a.Config.Indexer.HealthAddr,
		"server", fmt.Sprintf("%s:%d", a.Config.Server.Host, a.Config.Server.Port),
		"redis", a.Config.Storage.Redis.GetRedisExternalAddr(),
		"database", a.Config.Storage.Database.GetDatabaseExternalAddr(),
	)
	for name, chain := range a.Config.Chain.Chains {
		logger.Info("chain configured",
			"chain", name,
			"type", chain.NetworkType,
			"chain_id", chain.ChainID,
			"rpc", config.RedactURL(chain.RPC.HTTP),
		)
	}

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

	// producers publish events; the processor drains them. They use separate
	// wait groups so the channel is closed only after every producer stopped.
	var wg, processorWG sync.WaitGroup

	store := persistence.NewRedisBlockStore(a.redisClient)
	registry := persistence.NewRedisAddressStore(a.redisClient)
	pub := pubsub.NewChannelPublisher(1000)
	status := httpsrv.NewStatusRegistry()

	logger.Info("using redis persistence")

	// Move persisted state of any chain whose id was renamed before listeners
	// read it. Refuse to start on failure rather than index on a split state.
	for _, m := range a.Config.Chain.ApplicableMigrations() {
		moved, err := persistence.MigrateChainID(ctx, a.redisClient, m.From, m.To)
		if err != nil {
			logger.Error("chain id migration failed", "from", m.From, "to", m.To, "error", err)
			return
		}
		if moved > 0 {
			logger.Info("migrated chain state to new chain id", "from", m.From, "to", m.To, "keys", moved)
		}
	}

	// Reset chain state if --reset flag is set
	if a.indexerReset != nil && *a.indexerReset {
		for name, chain := range a.Config.Chain.Chains {
			if err := store.ClearChainState(ctx, chain.ChainID); err != nil {
				logger.Error("failed to clear chain state", "chain", name, "error", err)
			} else {
				logger.Info("chain state cleared", "chain", name, "chain_id", chain.ChainID)
			}
		}
	}

	// Health server
	startHealthServer(&wg, ctx, a.Config.Indexer.HealthAddr, store, status, a.Config.Env.Network, a.Config.Env.Environment)

	// Event processor
	startEventProcessor(&processorWG, pub)

	// Per-chain indexers + confirmation trackers
	for name, chain := range a.Config.Chain.Chains {
		chain.Name = name
		a.Config.Chain.Chains[name] = chain
		status.Register(name, chain.ChainID, string(chain.NetworkType))
		startChainIndexer(&wg, ctx, name, chain, registry, pub, store, status, a.indexerReset != nil && *a.indexerReset)

		switch chain.NetworkType {
		case domain.EVM:
			startConfirmationTracker(&wg, ctx, name, application.NewConfirmationTracker(chain, store, pub))
		case domain.SVM:
			startConfirmationTracker(&wg, ctx, name, application.NewSVMConfirmationTracker(chain, store, pub))
		}
	}

	<-ctx.Done()
	logger.Info("shutdown signal received, waiting for workers to stop")
	stop()
	wg.Wait()
	pub.Close()
	processorWG.Wait()
	logger.Info("indexer shutdown complete")
}

func startHealthServer(wg *sync.WaitGroup, ctx context.Context, addr string, store ports.BlockStore, status *httpsrv.StatusRegistry, network, env string) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		h := httpsrv.NewHealthServer(addr, store, status, network, env)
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
					"memo", event.Memo,
				)
			} else {
				logger.Info("transfer confirmed",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
					"memo", event.Memo,
				)
			}
		}
		logger.Info("event processor shutting down")
	}()
}

func startChainIndexer(wg *sync.WaitGroup, ctx context.Context, name string, chain config.ChainConfig, registry ports.AddressRegistry, pub *pubsub.ChannelPublisher, store ports.BlockStore, status *httpsrv.StatusRegistry, reset bool) {
	ci, err := application.NewChainIndexer(ctx, name, chain, registry, pub, store, status, reset)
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

// confirmationTracker promotes pending events to confirmed for one chain.
type confirmationTracker interface {
	Start(ctx context.Context) error
}

func startConfirmationTracker(wg *sync.WaitGroup, ctx context.Context, name string, ct confirmationTracker) {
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
