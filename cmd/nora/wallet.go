package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/internal/infrastructure/wallet"
)

// skipRedisAnnotation marks commands that never touch Redis, so they work on a
// machine that can reach Vault but not the data plane.
const skipRedisAnnotation = "nora/skip-redis"

func (a *App) newWalletCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "wallet",
		Short:       "Inspect the master wallet stored in Vault",
		Annotations: map[string]string{skipRedisAnnotation: "true"},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "address",
		Short: "Print the master (pool) wallet address read from Vault",
		Long: `Reads the master wallet secret from Vault (storage.vault and wallet.master in
the config) and prints the pool wallet's public address. The private key is
loaded to derive the address and is never printed or logged. Use it to check
that Vault access and the secret's location are configured correctly.`,
		Args: cobra.NoArgs,
		RunE: a.runWalletAddress,
	})
	return cmd
}

// loadMaster reads the master wallet from Vault using the loaded config.
func (a *App) loadMaster(ctx context.Context) (*wallet.Master, error) {
	m := a.Config.Wallet.Master
	if !m.Configured() {
		return nil, errors.New("wallet.master.secret_path is not configured")
	}
	client, err := a.Config.OpenVault(ctx)
	if err != nil {
		return nil, err
	}
	return wallet.LoadMaster(ctx, client, wallet.MasterSecret{
		Path:            m.SecretPath,
		PrivateKeyField: m.PrivateKeyField,
		MnemonicField:   m.MnemonicField,
	})
}

func (a *App) runWalletAddress(cmd *cobra.Command, _ []string) error {
	// Arguments are parsed; from here on a failure is a runtime error, not a usage mistake.
	cmd.SilenceUsage = true
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	master, err := a.loadMaster(ctx)
	if err != nil {
		return err
	}
	defer master.Destroy()

	fmt.Fprintln(cmd.OutOrStdout(), master.Pool.Address.Hex())
	if master.HD != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "hd mnemonic: loaded")
	}
	return nil
}
