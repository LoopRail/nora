// Package db is the `nora db` command: applying and inspecting the Postgres schema.
package db

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
)

// New returns the `nora db` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "db",
		Short:       "Manage the Postgres schema",
		Annotations: map[string]string{app.SkipRedisAnnotation: "true"},
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "migrate",
		Short: "Apply every pending migration",
		Long: `Applies the pending SQL migrations to the configured database, in order, each in
its own transaction. Safe to run repeatedly and from several instances at once (they
queue on a database lock). Migrations are forward-only: to undo a change, add a new
migration. Refuses to run if an already-applied migration was edited, or if the database
is newer than this binary.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runMigrate(a, cmd) },
	})

	var check bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show applied and pending migrations",
		Long:  "Shows what is applied and what is pending without changing anything. With --check it exits non-zero if anything is pending, for use as a deploy gate.",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return runStatus(a, cmd, check) },
	}
	status.Flags().BoolVar(&check, "check", false, "exit non-zero if any migration is pending")
	cmd.AddCommand(status)
	return cmd
}

func connect(a *app.App, cmd *cobra.Command) (context.Context, context.CancelFunc, func(), *postgres.Migrator, error) {
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)

	pool, err := postgres.Connect(ctx, a.Config.Storage.Database.GetDatabaseURL())
	if err != nil {
		cancel()
		return nil, nil, nil, nil, err
	}
	migs, err := postgres.Migrations()
	if err != nil {
		pool.Close()
		cancel()
		return nil, nil, nil, nil, err
	}
	return ctx, cancel, pool.Close, postgres.NewMigrator(pool, migs), nil
}

func runMigrate(a *app.App, cmd *cobra.Command) error {
	cmd.SilenceUsage = true
	ctx, cancel, closePool, m, err := connect(a, cmd)
	if err != nil {
		return err
	}
	defer cancel()
	defer closePool()

	out := cmd.OutOrStdout()
	done, err := m.Up(ctx)
	for _, mig := range done {
		fmt.Fprintf(out, "applied  %04d_%s\n", mig.Version, mig.Name)
	}
	if err != nil {
		return err
	}
	if len(done) == 0 {
		fmt.Fprintln(out, "nothing to do: the schema is up to date")
	}
	return nil
}

func runStatus(a *app.App, cmd *cobra.Command, check bool) error {
	cmd.SilenceUsage = true
	ctx, cancel, closePool, m, err := connect(a, cmd)
	if err != nil {
		return err
	}
	defer cancel()
	defer closePool()

	st, err := m.Status(ctx)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	for _, ap := range st.Applied {
		fmt.Fprintf(out, "applied  %04d_%s  (%s)\n", ap.Version, ap.Name, ap.AppliedAt.Format(time.RFC3339))
	}
	for _, p := range st.Pending {
		fmt.Fprintf(out, "pending  %04d_%s\n", p.Version, p.Name)
	}
	fmt.Fprintf(out, "%d applied, %d pending\n", len(st.Applied), len(st.Pending))
	if check && len(st.Pending) > 0 {
		return fmt.Errorf("%d migration(s) pending: run `nora db migrate`", len(st.Pending))
	}
	return nil
}
