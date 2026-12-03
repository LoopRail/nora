// Package api is the `nora api` command (not implemented yet).
package api

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
)

// New returns the `nora api` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api",
		Short: "Run the REST API server",
		RunE:  func(cmd *cobra.Command, args []string) error { return run(a) },
	}
	return cmd
}

func run(a *app.App) error {
	fmt.Printf("nora API server starting on %s:%d\n", a.Config.Server.Host, a.Config.Server.Port)
	return fmt.Errorf("api server not yet implemented")
}
