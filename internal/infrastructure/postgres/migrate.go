package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migrationLockID is the Postgres advisory lock that serialises migration runners,
// so two nora instances starting together cannot apply the same migration twice.
const migrationLockID int64 = 0x6e6f7261 // "nora"

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Migration is one numbered SQL file.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// Applied is a migration recorded in schema_migrations.
type Applied struct {
	Version   int
	Name      string
	Checksum  string
	AppliedAt time.Time
}

// LoadMigrations reads NNNN_name.sql files from fsys (in the directory dir), in version
// order. Versions must start at 1 and have no gaps or duplicates: a hole usually means a
// file was lost or merged badly, and applying around it would diverge environments.
func LoadMigrations(fsys fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration file %q must be named NNNN_name.sql (lower-case, digits and underscores)", e.Name())
		}
		body, err := fs.ReadFile(fsys, dir+"/"+e.Name())
		if err != nil {
			return nil, err
		}
		version, _ := strconv.Atoi(m[1])
		sum := sha256.Sum256(body)
		out = append(out, Migration{Version: version, Name: m[2], SQL: string(body), Checksum: hex.EncodeToString(sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if want := i + 1; m.Version != want {
			return nil, fmt.Errorf("migration versions must run 1,2,3... without gaps or duplicates: found %04d where %04d was expected", m.Version, want)
		}
		if strings.TrimSpace(m.SQL) == "" {
			return nil, fmt.Errorf("migration %04d_%s is empty", m.Version, m.Name)
		}
	}
	return out, nil
}

// Status is the state of the database relative to the available migrations.
type Status struct {
	Applied []Applied
	Pending []Migration
}

// Migrator applies migrations. They are forward-only: there are no down migrations,
// because rolling a production schema back with a script is how data is lost. To undo a
// change, write a new migration that undoes it.
type Migrator struct {
	pool       *pgxpool.Pool
	migrations []Migration
}

// NewMigrator validates the migrations and binds them to a pool.
func NewMigrator(pool *pgxpool.Pool, migrations []Migration) *Migrator {
	return &Migrator{pool: pool, migrations: migrations}
}

const createVersionTable = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    integer     PRIMARY KEY,
    name       text        NOT NULL,
    checksum   text        NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT now()
)`

// lock takes the advisory lock on a dedicated connection and returns a function that
// releases both. Session-level advisory locks belong to a connection, so the work
// that must be serialised has to run on this same connection.
func (m *Migrator) lock(ctx context.Context) (*pgxpool.Conn, func(), error) {
	conn, err := m.pool.Acquire(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("connect: %w", err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		conn.Release()
		return nil, nil, fmt.Errorf("take migration lock: %w", err)
	}
	return conn, func() {
		// The context may already be cancelled (shutdown); unlock regardless.
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLockID)
		conn.Release()
	}, nil
}

func appliedVersions(ctx context.Context, q pgx.Tx) ([]Applied, error) {
	rows, err := q.Query(ctx, "SELECT version, name, checksum, applied_at FROM schema_migrations ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Applied
	for rows.Next() {
		var a Applied
		if err := rows.Scan(&a.Version, &a.Name, &a.Checksum, &a.AppliedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// verify checks the recorded history against the files: every applied migration must
// still exist unchanged. An edited migration means this database and a fresh one would
// differ, which must be fixed by a new migration, never by editing history.
func (m *Migrator) verify(applied []Applied) error {
	byVersion := map[int]Migration{}
	for _, mig := range m.migrations {
		byVersion[mig.Version] = mig
	}
	for _, a := range applied {
		mig, ok := byVersion[a.Version]
		switch {
		case !ok:
			return fmt.Errorf("the database has migration %04d_%s applied, but no such file exists: this binary is older than the database", a.Version, a.Name)
		case mig.Checksum != a.Checksum:
			return fmt.Errorf("migration %04d_%s was edited after it was applied (checksum differs): never change an applied migration, add a new one", a.Version, a.Name)
		}
	}
	return nil
}

// Status reports what is applied and what is pending, without changing anything.
func (m *Migrator) Status(ctx context.Context) (Status, error) {
	var st Status
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return st, fmt.Errorf("connect: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('schema_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return st, err
	}
	if exists {
		if st.Applied, err = appliedVersions(ctx, tx); err != nil {
			return st, err
		}
	}
	if err := m.verify(st.Applied); err != nil {
		return st, err
	}
	for _, mig := range m.migrations {
		if mig.Version > len(st.Applied) {
			st.Pending = append(st.Pending, mig)
		}
	}
	return st, nil
}

// Up applies every pending migration, each in its own transaction, and returns the ones
// it applied. It is safe to run from several processes at once and to run repeatedly.
func (m *Migrator) Up(ctx context.Context) ([]Migration, error) {
	conn, unlock, err := m.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if _, err := conn.Exec(ctx, createVersionTable); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	applied, err := appliedVersions(ctx, tx)
	_ = tx.Rollback(ctx)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	if err := m.verify(applied); err != nil {
		return nil, err
	}

	var done []Migration
	for _, mig := range m.migrations {
		if mig.Version <= len(applied) {
			continue
		}
		if err := apply(ctx, conn, mig); err != nil {
			return done, fmt.Errorf("migration %04d_%s failed (nothing from it was applied): %w", mig.Version, mig.Name, err)
		}
		done = append(done, mig)
	}
	return done, nil
}

func apply(ctx context.Context, conn *pgxpool.Conn, mig Migration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Simple protocol (no bind parameters) so a file may hold many statements.
	if _, err := tx.Exec(ctx, mig.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		"INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)",
		mig.Version, mig.Name, mig.Checksum); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
