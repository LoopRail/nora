// Package app holds what every nora command shares: the loaded configuration, the
// Redis connection, and the start-up steps that run before a command does
// (secrets bootstrap, config loading, logger set-up).
//
// Commands live in cmd/nora/internal/commands/<name>, each in its own package, and
// receive an *App. The root command is assembled in cmd/nora/internal/cli.
package app

import (
	"context"
	"io"
	"os"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/pkg/logger"
)

// SkipRedisAnnotation marks a command (or a parent command) that never touches
// Redis, so it works on a machine that can reach Vault or Blnk but not the data
// plane. Such commands also log to stderr so their stdout is just data.
const SkipRedisAnnotation = "nora/skip-redis"

// DefaultConfigFile is used when -c is not given.
const DefaultConfigFile = "config/config.dev.yaml"

// App is the shared state of one nora invocation.
type App struct {
	ConfigFile   string
	Config       *config.AppConfig
	Redis        *redis.Client
	IndexerReset bool // nora indexer --reset
	UseInfisical bool // --infisical
}

// New returns an App with defaults. Flags and PreRun fill in the rest.
func New() *App { return &App{ConfigFile: DefaultConfigFile} }

// Close releases the Redis connection, if one was opened.
func (a *App) Close() {
	if a.Redis != nil {
		a.Redis.Close()
	}
}

// SkipsRedis reports whether cmd (or an ancestor) opted out of the Redis connection.
func SkipsRedis(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[SkipRedisAnnotation] == "true" {
			return true
		}
	}
	return false
}

// PreRun is the root command's PersistentPreRunE: it bootstraps secrets, loads the
// config, configures logging and (unless the command opted out) connects to Redis.
func (a *App) PreRun(cmd *cobra.Command, _ []string) error {
	// Commands whose stdout is data (e.g. `wallet address`) log to stderr.
	logOut := io.Writer(os.Stdout)
	if SkipsRedis(cmd) {
		logOut = cmd.ErrOrStderr()
		logger.SetGlobal(logger.New(logger.Config{Level: logger.LevelInfo, Writers: []io.Writer{logOut}}))
	}

	logger.Info("loading config", "file", a.ConfigFile)

	// Secrets first: the config's ${VAR} substitutions read the environment.
	if err := a.BootstrapSecrets(cmd); err != nil {
		return err
	}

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
		Level:   lvl,
		Writers: []io.Writer{logOut},
		JSON:    a.Config.Indexer.LogJSON,
	}))

	logger.Info("config loaded", "chains", len(a.Config.Chain.Chains))

	if SkipsRedis(cmd) {
		return nil
	}
	return a.connectRedis()
}

func (a *App) connectRedis() error {
	a.Redis = redis.NewClient(&redis.Options{
		Addr:     a.Config.Storage.Redis.GetRedisAddr(),
		Password: a.Config.Storage.Redis.Password,
		Username: a.Config.Storage.Redis.Username,
		DB:       0,
	})
	if err := a.Redis.Ping(context.Background()).Err(); err != nil {
		logger.Warn("redis unavailable", "error", err)
		return err
	}
	return nil
}
