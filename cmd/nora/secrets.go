package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/vault/infisical"
)

// bootstrapSecrets loads secrets from Infisical into the process environment
// BEFORE the config file is read, so `${VAR}` substitution in the YAML sees
// them. Its settings therefore come from the environment (INFISICAL_*, see
// infisical.ConfigFromEnv) or the --infisical flag, not from the config file.
//
// It is off unless enabled, and it fails closed: if Infisical is enabled but
// unreachable or misconfigured, startup stops rather than running with
// missing secrets. Existing environment variables win unless
// INFISICAL_OVERRIDE_ENV is set. The bootstrap credentials are removed from the
// environment as soon as they have been used.
func (a *App) bootstrapSecrets(cmd *cobra.Command) error {
	cfg := infisical.ConfigFromEnv(os.LookupEnv)
	if a.useInfisical {
		cfg.Enabled = true
	}
	if !cfg.Enabled {
		return nil
	}

	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	client, err := infisical.New(ctx, cfg)
	// The credentials are only needed to log in; don't leave them in the
	// environment for child processes or environment dumps.
	infisical.ScrubCredentials()
	if err != nil {
		return err
	}

	res, err := client.LoadEnv(ctx)
	if err != nil {
		return fmt.Errorf("load secrets from infisical: %w", err)
	}

	logger.Info("loaded secrets from infisical", "source", cfg.String(), "result", res.Summary())
	if len(res.Applied) > 0 {
		logger.Debug("infisical variables applied", "names", res.Applied)
	}
	if len(res.Invalid) > 0 {
		logger.Warn("infisical secrets skipped: not valid environment variable names", "names", res.Invalid)
	}
	return nil
}
