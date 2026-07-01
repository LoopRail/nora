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
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	httpsrv "github.com/LoopRail/nora/internal/infrastructure/http"
	"github.com/LoopRail/nora/pkg/tokens"
	"github.com/spf13/cobra"
)

var (
	configPath string
	logLevel   string
	logJSON    bool
	healthAddr string
)

func main() {
	rootCmd := &cobra.Command{
		Use:   "indexer",
		Short: "Nora multi-chain deposit indexer",
		Long:  `Listens for token transfers across configured EVM and SVM chains.`,
		RunE:  run,
	}

	rootCmd.Flags().StringVarP(&configPath, "config", "c", "config/token.testnet.yaml", "path to token config file")
	rootCmd.Flags().StringVarP(&logLevel, "log-level", "l", "info", "log level: debug|info|warn|error")
	rootCmd.Flags().BoolVar(&logJSON, "log-json", false, "output logs as JSON")
	rootCmd.Flags().StringVar(&healthAddr, "health-addr", ":9090", "address for health/metrics HTTP server")

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func run(cmd *cobra.Command, _ []string) error {
	// -----------------------------------------------------------------------
	// Configure logger
	// -----------------------------------------------------------------------
	lvl := logger.LevelInfo
	switch logLevel {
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
		JSON:      logJSON,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// -----------------------------------------------------------------------
	// Load configuration
	// -----------------------------------------------------------------------
	logger.Info("loading token config", "path", configPath)
	cfg, err := tokens.Load(configPath)
	if err != nil {
		logger.Error("failed to load config", "error", err)
		return err
	}

	chainCount := len(cfg.Chains)
	if chainCount == 0 {
		logger.Error("no chains configured")
		return nil
	}
	logger.Info("config loaded", "chains", chainCount)

	// -----------------------------------------------------------------------
	// Shared state
	// -----------------------------------------------------------------------
	store := persistence.NewMemoryStore()
	registry := domain.NewAddressRegistry()
	pub := pubsub.NewChannelPublisher(1000)

	// -----------------------------------------------------------------------
	// Health / metrics server
	// -----------------------------------------------------------------------
	var healthWg sync.WaitGroup
	healthWg.Add(1)
	go func() {
		defer healthWg.Done()
		h := httpsrv.NewHealthServer(healthAddr, store)
		if err := h.Start(ctx); err != nil {
			logger.Error("health server exited", "error", err)
		}
	}()

	// -----------------------------------------------------------------------
	// Event processor — consumes from the shared channel.
	// TODO: push to Redis / DB / sweeper queue.
	// -----------------------------------------------------------------------
	var processorWg sync.WaitGroup
	processorWg.Add(1)
	go func() {
		defer processorWg.Done()
		for event := range pub.C() {
			if event.Status == consts.StatusPending {
				logger.Info("transfer detected (pending)",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"token", event.Token,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
				)
			} else {
				logger.Info("transfer confirmed",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"token", event.Token,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
				)
			}
		}
		logger.Info("event processor shutting down")
	}()

	// -----------------------------------------------------------------------
	// Start one indexer + confirmation tracker per chain.
	// -----------------------------------------------------------------------
	var indexersWg sync.WaitGroup
	for name, chain := range cfg.Chains {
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

		// EVM chains need a confirmation tracker for re-org safe finality.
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

	// -----------------------------------------------------------------------
	// Wait for shutdown signal.
	// -----------------------------------------------------------------------
	<-ctx.Done()
	logger.Info("shutdown signal received, waiting for workers to stop")

	// Cancel context so all indexers / trackers exit.
	stop()

	// Wait for all chain indexers + confirmation trackers to finish.
	indexersWg.Wait()

	// Close publisher channel so processor exits.
	pub.Close()

	// Wait for processor to drain remaining events.
	processorWg.Wait()

	// Wait for health server to shut down.
	healthWg.Wait()

	logger.Info("indexer shutdown complete")
	return nil
}
