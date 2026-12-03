// Package postgres is nora's relational storage: the connection pool, the forward-only
// migration runner and the SQL migrations themselves (migrations/NNNN_name.sql, embedded
// into the binary).
//
// Redis holds the indexer's hot state (cursors, the watch list). Postgres holds what must
// never be lost or guessed: wallets, how they were derived, and every deposit seen.
package postgres

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the embedded migrations, validated.
func Migrations() ([]Migration, error) { return LoadMigrations(migrationFiles, "migrations") }

// Connect opens a connection pool and verifies the database answers. The URL may carry
// a password, so it is never included in returned errors.
func Connect(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid database url: %s", redactParseError(err))
	}
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	cfg.MaxConnLifetime = time.Hour
	cfg.HealthCheckPeriod = time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", scrubURL(err, databaseURL))
	}
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("cannot reach the database at %s:%d: %w", cfg.ConnConfig.Host, cfg.ConnConfig.Port, scrubURL(err, databaseURL))
	}
	return pool, nil
}

// MigrateUp connects and applies every pending migration.
func MigrateUp(ctx context.Context, pool *pgxpool.Pool) ([]Migration, error) {
	migs, err := Migrations()
	if err != nil {
		return nil, err
	}
	return NewMigrator(pool, migs).Up(ctx)
}
