// Package indexer is the `nora indexer` command: it runs a listener and a
// confirmation tracker for every configured chain, plus the health server.
//
//	indexer.go        the command and its start-up / shutdown flow
//	workers.go        the long-running workers it starts
//	state.go          chain-id migration and --reset
//	observability.go  Sentry, Loki and the Grafana dashboard
package indexer

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	httpsrv "github.com/LoopRail/nora/internal/infrastructure/http"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	"github.com/LoopRail/nora/pkg/logger"
)

// New returns the `nora indexer` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "indexer",
		Short: "Run the multi-chain deposit indexer",
		Run:   func(cmd *cobra.Command, _ []string) { run(a, cmd) },
	}
	cmd.Flags().BoolVar(&a.IndexerReset, "reset", false, "clear all chain state and re-index from scratch")
	return cmd
}

// drainTimeout is how long storing already-received events may continue after shutdown starts.
const drainTimeout = 30 * time.Second

func run(a *app.App, cmd *cobra.Command) {
	// Honour a caller-supplied context (ExecuteContext) so the command can be
	// driven and stopped programmatically; signals still stop it.
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	defer setupObservability(a)()

	chains := a.Config.Chains()
	logStartup(a, chains)
	pushDashboard(a, chains)

	if a.Redis == nil {
		logger.Error("redis not available, indexer requires redis")
		return
	}

	store := persistence.NewRedisBlockStore(a.Redis)
	registry := persistence.NewRedisAddressStore(a.Redis)
	pub := pubsub.NewChannelPublisher(1000)
	status := httpsrv.NewStatusRegistry()
	logger.Info("using redis persistence")

	if err := migrateChainIDs(ctx, a.Redis, chains); err != nil {
		logger.Error("refusing to start", "error", err)
		return
	}
	if a.IndexerReset {
		resetState(ctx, store, chains)
	}

	st, err := openStorage(ctx, a, chains, registry)
	if err != nil {
		logger.Error("refusing to start", "error", err)
		return
	}
	var handler eventHandler
	if st != nil {
		defer st.close()
		handler = st.recorder
	}

	// Producers publish events and a processor drains them. They use separate wait
	// groups so the channel is closed only after every producer has stopped.
	var wg, processorWG sync.WaitGroup

	// The processor outlives ctx: after a shutdown signal it still stores the events
	// already received, but only for drainTimeout, so a dead database cannot hold the
	// process up forever.
	procCtx, cancelProc := context.WithCancel(context.Background())
	defer cancelProc()
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-time.After(drainTimeout):
				cancelProc()
			case <-procCtx.Done():
			}
		case <-procCtx.Done():
		}
	}()

	if st != nil {
		wg.Add(1)
		go func() { defer wg.Done(); st.syncer.Run(ctx, watchSyncInterval) }()
		if st.crediter != nil {
			wg.Add(1)
			go func() { defer wg.Done(); st.crediter.Run(ctx, creditInterval) }()
		}
	}

	startHealthServer(&wg, ctx, a.Config.Indexer.HealthAddr, store, status, a.Config.Env.Network, a.Config.Env.Environment)
	startEventProcessor(&processorWG, procCtx, pub, handler)

	deps := blockchain.Deps{Watched: registry, Publisher: pub, Store: store, Status: status}
	for name, chain := range chains {
		status.Register(name, chain.ChainID, string(chain.NetworkType))
		startChainIndexer(&wg, ctx, name, chain, deps, status)

		// nil for networks whose transactions are final on arrival (Stellar).
		if tracker := blockchain.NewConfirmationTracker(chain, store, pub, deps.Timing); tracker != nil {
			startConfirmationTracker(&wg, ctx, name, tracker)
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

// logStartup records what is about to run. RPC URLs are redacted: they carry API keys.
func logStartup(a *app.App, chains map[string]domain.Chain) {
	logger.Info("config loaded", "chains", len(chains))
	logger.Info("services starting",
		"health_server", a.Config.Indexer.HealthAddr,
		"server", fmt.Sprintf("%s:%d", a.Config.Server.Host, a.Config.Server.Port),
		"redis", a.Config.Storage.Redis.GetRedisExternalAddr(),
		"database", a.Config.Storage.Database.GetDatabaseExternalAddr(),
	)
	for name, chain := range chains {
		logger.Info("chain configured",
			"chain", name,
			"type", chain.NetworkType,
			"chain_id", chain.ChainID,
			"rpc", domain.RedactURL(chain.RPC.HTTP),
		)
	}
}
