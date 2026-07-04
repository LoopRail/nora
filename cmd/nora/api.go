package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func (a *App) newAPICmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api",
		Short: "Run the REST API server",
		RunE:  a.runAPI,
	}
	return cmd
}

func (a *App) runAPI(_ *cobra.Command, _ []string) error {
	fmt.Printf("nora API server starting on %s:%d\n", a.Config.Server.Host, a.Config.Server.Port)
	return fmt.Errorf("api server not yet implemented")
}
