package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var (
	port string
)

func main() {
	rootCmd := &cobra.Command{
		Use:   "api",
		Short: "Nora REST API server",
		Long:  `Serves the Nora REST API for deposits, withdrawals, and wallet management.`,
		RunE:  run,
	}

	rootCmd.Flags().StringVarP(&port, "port", "p", "8080", "HTTP port to listen on")

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func run(cmd *cobra.Command, _ []string) error {
	fmt.Printf("nora API server starting on :%s\n", port)
	return fmt.Errorf("api server not yet implemented")
}
