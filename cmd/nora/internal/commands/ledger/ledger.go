// Package ledger is the `nora ledger` command: inspecting the internal Blnk ledger.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/pkg/blnk"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
)

// New returns the `nora ledger` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "ledger",
		Short:       "Inspect the internal Blnk ledger",
		Annotations: map[string]string{app.SkipRedisAnnotation: "true"},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "Verify the connection, API key and configured ledger",
		Long: `Checks, in order, that the Blnk server is reachable and healthy, that the API key
is accepted, and that ledger.customer_ledger_id exists. Needs no Redis. Prints one
line per check on stdout (logs go to stderr) and exits non-zero on the first failure.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return runCheck(a, cmd) },
	})
	return cmd
}

func runCheck(a *app.App, cmd *cobra.Command) error {
	cmd.SilenceUsage = true
	out := cmd.OutOrStdout()

	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	client, err := a.Config.OpenLedger()
	if err != nil {
		return err
	}

	// Health needs no key, so it only proves the server is reachable.
	h, err := client.Health(ctx)
	if err != nil {
		return fmt.Errorf("blnk is not reachable: %w", err)
	}
	if !h.Healthy() {
		return fmt.Errorf("blnk reports status %q", h.Status)
	}
	fmt.Fprintf(out, "health: %s\n", h.Status)

	// Reading a ledger needs the key, so it proves authentication too.
	id := a.Config.Ledger.CustomerLedgerID
	if id == "" {
		ledgers, err := client.Ledgers.List(ctx)
		if err != nil {
			return explainLedgerError(err, "")
		}
		fmt.Fprintf(out, "auth: ok (%d ledgers visible)\n", len(ledgers))
		fmt.Fprintln(out, "note: ledger.customer_ledger_id is not set")
		return nil
	}
	l, err := client.Ledgers.Get(ctx, id)
	if err != nil {
		return explainLedgerError(err, id)
	}
	fmt.Fprintln(out, "auth: ok")
	fmt.Fprintf(out, "ledger: %s (%s)\n", l.LedgerID, l.Name)
	return nil
}

func explainLedgerError(err error, ledgerID string) error {
	switch {
	case blnk.IsUnauthorized(err):
		return fmt.Errorf("blnk rejected the API key (check ledger.api_key): %w", err)
	case blnk.IsNotFound(err) && ledgerID != "":
		return fmt.Errorf("ledger %q was not found (check ledger.customer_ledger_id): %w", ledgerID, err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("timed out talking to blnk: %w", err)
	}
	return err
}
