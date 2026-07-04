package main

import (
	"io"
	"os"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// App holds shared state for all commands.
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
		Use:              "nora",
		Short:            "Nora multi-chain infrastructure",
		PersistentPreRunE: a.loadConfig,
	}

	cmd.PersistentFlags().StringVarP(
		&a.ConfigFile,
		"config", "c",
		"config/config.dev.yaml",
		"path to config file",
	)

	cmd.AddCommand(
		a.newIndexerCmd(),
		a.newAPICmd(),
	)

	return cmd
}

func (a *App) loadConfig(_ *cobra.Command, _ []string) error {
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
		JSON:      a.Config.Indexer.LogJSON,
	}))

	return nil
}

// ---------------------------------------------------------------------------

func main() {
	app := NewApp()
	if err := app.NewRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}
