// Package cli assembles the nora command tree. It is the only place that knows
// which commands exist; each command lives in cmd/nora/internal/commands/<name>.
package cli

import (
	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/api"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/chains"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/db"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/indexer"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/ledger"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/wallet"
	"github.com/LoopRail/nora/cmd/nora/internal/commands/watch"
)

// CLI is a runnable nora: the root command and the state its commands share.
type CLI struct {
	App  *app.App
	Root *cobra.Command
}

// New builds the command tree. Call Close when finished to release connections.
func New() *CLI {
	a := app.New()

	root := &cobra.Command{
		Use:               "nora",
		Short:             "Nora multi-chain infrastructure",
		PersistentPreRunE: a.PreRun,
	}
	root.PersistentFlags().StringVarP(&a.ConfigFile, "config", "c", app.DefaultConfigFile, "path to config file")
	root.PersistentFlags().BoolVar(&a.UseInfisical, "infisical", false,
		"load secrets from Infisical into the environment before reading the config (or set INFISICAL_ENABLED=true)")

	root.AddCommand(
		indexer.New(a),
		api.New(a),
		watch.New(a),
		wallet.New(a),
		ledger.New(a),
		chains.New(a),
		db.New(a),
	)
	return &CLI{App: a, Root: root}
}

// Close releases what the commands opened (the Redis connection).
func (c *CLI) Close() { c.App.Close() }
