// Package watch is the `nora watch` command: managing the addresses the indexer watches.
package watch

import (
	"context"
	"fmt"
	"sort"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
)

// New returns the `nora watch` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Manage watched addresses",
	}

	addCmd := &cobra.Command{
		Use:   "add [chain_id] [address]",
		Short: "Add a wallet address to watch",
		Args:  cobra.ExactArgs(2),
		RunE:  func(cmd *cobra.Command, args []string) error { return runAdd(a, cmd, args) },
	}

	listCmd := &cobra.Command{
		Use:   "list [chain_id]",
		Short: "List watched addresses for a chain",
		Args:  cobra.ExactArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return runList(a, cmd, args) },
	}

	rmCmd := &cobra.Command{
		Use:   "rm [chain_id] [address]",
		Short: "Remove a watched address",
		Args:  cobra.ExactArgs(2),
		RunE:  func(cmd *cobra.Command, args []string) error { return runRemove(a, cmd, args) },
	}

	cmd.AddCommand(addCmd, listCmd, rmCmd)
	return cmd
}

// resolveWatchTarget parses the chain id argument and finds the chain in the
// config, so an unknown id is reported instead of silently creating a watch
// list no listener will ever read.
func resolveTarget(a *app.App, arg string) (domain.Chain, error) {
	var chainID int64
	if _, err := fmt.Sscanf(arg, "%d", &chainID); err != nil || fmt.Sprint(chainID) != arg {
		return domain.Chain{}, fmt.Errorf("invalid chain_id %q: expected a number", arg)
	}
	chain, _, ok := domain.ChainByID(a.Config.Chains(), chainID)
	if !ok {
		return domain.Chain{}, fmt.Errorf("chain_id %d is not configured (run with the right -c config, or check the id)", chainID)
	}
	return chain, nil
}

func runAdd(a *app.App, cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	chain, err := resolveTarget(a, args[0])
	if err != nil {
		return err
	}
	addr := args[1]
	if err := domain.ValidateAddress(chain.NetworkType, addr); err != nil {
		return fmt.Errorf("chain %d (%s): %w", chain.ChainID, chain.Name, err)
	}

	registry := persistence.NewRedisAddressStore(a.Redis)
	if err := registry.AddAddress(context.Background(), chain.ChainID, addr); err != nil {
		return fmt.Errorf("add address: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "watching %s on chain %d (%s)\n", addr, chain.ChainID, chain.Name)
	return nil
}

func runList(a *app.App, cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	chain, err := resolveTarget(a, args[0])
	if err != nil {
		return err
	}

	registry := persistence.NewRedisAddressStore(a.Redis)
	addrs, err := registry.ListAddresses(context.Background(), chain.ChainID)
	if err != nil {
		return fmt.Errorf("list addresses: %w", err)
	}

	out := cmd.OutOrStdout()
	if len(addrs) == 0 {
		fmt.Fprintf(out, "no watched addresses for chain %d\n", chain.ChainID)
		return nil
	}
	sort.Strings(addrs)
	fmt.Fprintf(out, "watched addresses for chain %d:\n", chain.ChainID)
	for _, addr := range addrs {
		fmt.Fprintf(out, "  %s\n", addr)
	}
	return nil
}

func runRemove(a *app.App, cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	chain, err := resolveTarget(a, args[0])
	if err != nil {
		return err
	}
	addr := args[1]

	registry := persistence.NewRedisAddressStore(a.Redis)
	if err := registry.RemoveAddress(context.Background(), chain.ChainID, addr); err != nil {
		return fmt.Errorf("remove address: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "no longer watching %s on chain %d\n", addr, chain.ChainID)
	return nil
}
