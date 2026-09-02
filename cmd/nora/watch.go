package main

import (
	"context"
	"fmt"

	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/spf13/cobra"
)

func (a *App) newWatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Manage watched addresses",
	}

	addCmd := &cobra.Command{
		Use:   "add [chain_id] [address]",
		Short: "Add a wallet address to watch",
		Args:  cobra.ExactArgs(2),
		Run:   a.runWatchAdd,
	}

	listCmd := &cobra.Command{
		Use:   "list [chain_id]",
		Short: "List watched addresses for a chain",
		Args:  cobra.ExactArgs(1),
		Run:   a.runWatchList,
	}

	rmCmd := &cobra.Command{
		Use:   "rm [chain_id] [address]",
		Short: "Remove a watched address",
		Args:  cobra.ExactArgs(2),
		Run:   a.runWatchRemove,
	}

	cmd.AddCommand(addCmd, listCmd, rmCmd)
	return cmd
}

func (a *App) runWatchAdd(_ *cobra.Command, args []string) {
	var chainID int64
	if _, err := fmt.Sscanf(args[0], "%d", &chainID); err != nil {
		logger.Error("invalid chain_id", "value", args[0], "error", err)
		return
	}

	addr := args[1]
	ctx := context.Background()
	registry := persistence.NewRedisAddressStore(a.redisClient)

	if err := registry.AddAddress(ctx, chainID, addr); err != nil {
		logger.Error("failed to add address", "chain_id", chainID, "address", addr, "error", err)
		return
	}
	logger.Info("address added", "chain_id", chainID, "address", addr)
}

func (a *App) runWatchList(_ *cobra.Command, args []string) {
	var chainID int64
	if _, err := fmt.Sscanf(args[0], "%d", &chainID); err != nil {
		logger.Error("invalid chain_id", "value", args[0], "error", err)
		return
	}

	ctx := context.Background()
	registry := persistence.NewRedisAddressStore(a.redisClient)

	addrs, err := registry.ListAddresses(ctx, chainID)
	if err != nil {
		logger.Error("failed to list addresses", "chain_id", chainID, "error", err)
		return
	}

	if len(addrs) == 0 {
		fmt.Printf("no watched addresses for chain %d\n", chainID)
		return
	}

	fmt.Printf("watched addresses for chain %d:\n", chainID)
	for _, a := range addrs {
		fmt.Printf("  %s\n", a)
	}
}

func (a *App) runWatchRemove(_ *cobra.Command, args []string) {
	var chainID int64
	if _, err := fmt.Sscanf(args[0], "%d", &chainID); err != nil {
		logger.Error("invalid chain_id", "value", args[0], "error", err)
		return
	}

	addr := args[1]
	ctx := context.Background()
	registry := persistence.NewRedisAddressStore(a.redisClient)

	if err := registry.RemoveAddress(ctx, chainID, addr); err != nil {
		logger.Error("failed to remove address", "chain_id", chainID, "address", addr, "error", err)
		return
	}
	logger.Info("address removed", "chain_id", chainID, "address", addr)
}
