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
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// App holds shared state for all indexer commands.
// ---------------------------------------------------------------------------

type App struct {
	ConfigFile string
	Config     *config.AppConfig
}

func NewApp() *App {
	return &App{}
}

func (a *App) NewRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "indexer",
		Short: "Nora multi-chain deposit indexer",
		Long:  "Listens for token transfers across configured EVM and SVM chains.",
		PersistentPreRunE: a.loadConfig,
	}

	cmd.PersistentFlags().StringVarP(
		&a.ConfigFile,
		"config", "c",
		"config/config.dev.yaml",
		"path to config file",
	)

	cmd.AddCommand(a.newStartCmd())

	return cmd
}

// ---------------------------------------------------------------------------
// PersistentPreRunE — runs before every subcommand.
// ---------------------------------------------------------------------------

func (a *App) loadConfig(cmd *cobra.Command, _ []string) error {
	cfg, err := config.LoadConfig(a.ConfigFile)
	if err != nil {
		return err
	}
	a.Config = &cfg

	lvl := logger.LevelInfo
	switch a.Config.Indexer.LogLevel {
	case "debug":
		lvl = logger.LevelDebug
	case "warn":
		lvl = logger.LevelWarn
	case "error":
		lvl = logger.LevelError
	}
	logger.SetGlobal(logger.New(logger.Config{
		Level:     lvl,
		Writers:   []io.Writer{os.Stdout},
		AddSource: false,
		JSON:      a.Config.Indexer.LogJSON,
	}))

	return nil
}

// ---------------------------------------------------------------------------
// start — runs all chain indexers.
// ---------------------------------------------------------------------------

func (a *App) newStartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start all chain indexers",
		RunE:  a.start,
	}
}

func (a *App) start(_ *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	store := persistence.NewMemoryStore()
	registry := persistence.NewMemoryAddressRegistry()
	pub := pubsub.NewChannelPublisher(1000)

	var healthWg sync.WaitGroup
	healthWg.Add(1)
	go func() {
		defer healthWg.Done()
		h := httpsrv.NewHealthServer(a.Config.Indexer.HealthAddr, store)
		if err := h.Start(ctx); err != nil {
			logger.Error("health server exited", "error", err)
		}
	}()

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

// ---------------------------------------------------------------------------

func main() {
	app := NewApp()
	if err := app.NewRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}
