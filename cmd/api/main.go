package main

import (
	"fmt"
	"os"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// App holds shared state for all API commands.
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
		Use:              "api",
		Short:            "Nora REST API server",
		Long:             "Serves the Nora REST API for deposits, withdrawals, and wallet management.",
		PersistentPreRunE: a.loadConfig,
	}

	cmd.PersistentFlags().StringVarP(
		&a.ConfigFile,
		"config", "c",
		"config/config.dev.yaml",
		"path to config file",
	)

	cmd.AddCommand(a.newServeCmd())

	return cmd
}

func (a *App) loadConfig(_ *cobra.Command, _ []string) error {
	cfg, err := config.LoadConfig(a.ConfigFile)
	if err != nil {
		return err
	}
	a.Config = &cfg
	return nil
}

// ---------------------------------------------------------------------------
// serve — starts the HTTP server.
// ---------------------------------------------------------------------------

func (a *App) newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP server",
		RunE:  a.serve,
	}
}

func (a *App) serve(_ *cobra.Command, _ []string) error {
	fmt.Printf("nora API server starting on :%s\n", a.Config.Server.Host)
	return fmt.Errorf("api server not yet implemented")
}

// ---------------------------------------------------------------------------

func main() {
	app := NewApp()
	if err := app.NewRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}
