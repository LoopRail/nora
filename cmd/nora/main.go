package main

import (
	"context"
	"io"
	"os"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// App holds shared state for all commands.
// ---------------------------------------------------------------------------

type App struct {
	configFile   string
	Config       *config.AppConfig
	redisClient  *redis.Client
	indexerReset *bool
	useInfisical bool
}

func NewApp() *App {
	return &App{}
}

func (a *App) NewRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "nora",
		Short:             "Nora multi-chain infrastructure",
		PersistentPreRunE: a.loadConfig,
	}

	cmd.PersistentFlags().StringVarP(
		&a.configFile,
		"config", "c",
		"config/config.dev.yaml",
		"path to config file",
	)

	cmd.PersistentFlags().BoolVar(
		&a.useInfisical,
		"infisical", false,
		"load secrets from Infisical into the environment before reading the config (or set INFISICAL_ENABLED=true)",
	)

	cmd.AddCommand(
		a.newIndexerCmd(),
		a.newAPICmd(),
		a.newWatchCmd(),
		a.newWalletCmd(),
		a.newLedgerCmd(),
		a.newChainsCmd(),
	)

	return cmd
}

func (a *App) Close() {
	if a.redisClient != nil {
		a.redisClient.Close()
	}
}

// skipsRedis reports whether cmd (or an ancestor) opted out of the Redis connection.
func skipsRedis(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[skipRedisAnnotation] == "true" {
			return true
		}
	}
	return false
}

func (a *App) loadConfig(cmd *cobra.Command, _ []string) error {
	// Commands whose stdout is data (e.g. `wallet address`) log to stderr.
	logOut := io.Writer(os.Stdout)
	if skipsRedis(cmd) {
		logOut = cmd.ErrOrStderr()
		logger.SetGlobal(logger.New(logger.Config{Level: logger.LevelInfo, Writers: []io.Writer{logOut}}))
	}

	logger.Info("loading config", "file", a.configFile)

	// Secrets first: the config's ${VAR} substitutions read the environment.
	if err := a.bootstrapSecrets(cmd); err != nil {
		return err
	}

	cfg, err := config.LoadConfig(a.configFile)
	if err != nil {
		return err
	}
	a.Config = &cfg

	// Logger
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
		Level:   lvl,
		Writers: []io.Writer{logOut},
		JSON:    a.Config.Indexer.LogJSON,
	}))

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	if skipsRedis(cmd) {
		return nil
	}
	return a.createRedisClient()
}

func (a *App) createRedisClient() error {
	// Redis client
	a.redisClient = redis.NewClient(&redis.Options{
		Addr:     a.Config.Storage.Redis.GetRedisAddr(),
		Password: a.Config.Storage.Redis.Password,
		Username: a.Config.Storage.Redis.Username,
		DB:       0,
	})
	if err := a.redisClient.Ping(context.Background()).Err(); err != nil {
		logger.Warn("redis unavailable", "error", err)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------

func main() {
	app := NewApp()
	defer app.Close()

	if err := app.NewRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}
