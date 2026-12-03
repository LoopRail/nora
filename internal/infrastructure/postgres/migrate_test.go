package postgres_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
)

func files(m map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, body := range m {
		out["migrations/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return out
}

func TestLoadMigrations_Validation(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string // empty = valid
	}{
		{"valid, sorted by version not by name", map[string]string{"0002_b.sql": "select 2", "0001_a.sql": "select 1"}, ""},
		{"a gap", map[string]string{"0001_a.sql": "select 1", "0003_c.sql": "select 3"}, "without gaps"},
		{"does not start at 1", map[string]string{"0002_b.sql": "select 2"}, "without gaps"},
		{"duplicate version", map[string]string{"0001_a.sql": "select 1", "0001_b.sql": "select 2"}, "without gaps"},
		{"bad file name", map[string]string{"1_a.sql": "select 1"}, "must be named NNNN_name.sql"},
		{"upper case name", map[string]string{"0001_Add.sql": "select 1"}, "must be named NNNN_name.sql"},
		{"not sql", map[string]string{"0001_a.txt": "select 1"}, "must be named NNNN_name.sql"},
		{"empty file", map[string]string{"0001_a.sql": "  \n"}, "is empty"},
	}
	for _, tt := range tests {
		_, err := postgres.LoadMigrations(files(tt.files), "migrations")
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestEmbeddedMigrationsAreValid(t *testing.T) {
	migs, err := postgres.Migrations()
	if err != nil || len(migs) < 3 {
		t.Fatalf("migrations = %d, %v", len(migs), err)
	}
	for _, m := range migs {
		if len(m.Checksum) != 64 {
			t.Errorf("%04d has no checksum", m.Version)
		}
	}
}

func migratorFor(t *testing.T, pool *pgxpool.Pool, fs map[string]string) *postgres.Migrator {
	t.Helper()
	migs, err := postgres.LoadMigrations(files(fs), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewMigrator(pool, migs)
}

func TestUp_AppliesEverythingOnceAndIsIdempotent(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	ctx := context.Background()

	done, err := postgres.MigrateUp(ctx, pool)
	if err != nil || len(done) < 3 {
		t.Fatalf("first run applied %d, %v", len(done), err)
	}
	again, err := postgres.MigrateUp(ctx, pool)
	if err != nil || len(again) != 0 {
		t.Fatalf("second run applied %d, %v; want nothing", len(again), err)
	}

	migs, _ := postgres.Migrations()
	st, err := postgres.NewMigrator(pool, migs).Status(ctx)
	if err != nil || len(st.Applied) != len(migs) || len(st.Pending) != 0 {
		t.Errorf("status = %d applied, %d pending, %v", len(st.Applied), len(st.Pending), err)
	}
}

func TestStatus_ReportsPendingWithoutChangingAnything(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	m := migratorFor(t, pool, map[string]string{"0001_a.sql": "CREATE TABLE a (id int)", "0002_b.sql": "CREATE TABLE b (id int)"})

	st, err := m.Status(context.Background())
	if err != nil || len(st.Applied) != 0 || len(st.Pending) != 2 {
		t.Fatalf("fresh database: %d applied, %d pending, %v", len(st.Applied), len(st.Pending), err)
	}
	var exists bool
	_ = pool.QueryRow(context.Background(), "SELECT to_regclass('a') IS NOT NULL OR to_regclass('schema_migrations') IS NOT NULL").Scan(&exists)
	if exists {
		t.Error("Status must be read-only")
	}
}

func TestUp_RunnersStartingTogetherApplyEachMigrationExactlyOnce(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	// Not idempotent SQL: running it twice would fail with "already exists".
	m := migratorFor(t, pool, map[string]string{
		"0001_a.sql": "CREATE TABLE a (id int)",
		"0002_b.sql": "CREATE TABLE b (id int)",
		"0003_c.sql": "CREATE TABLE c (id int)",
	})

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	counts := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, err := m.Up(context.Background())
			errs <- err
			counts <- len(done)
		}()
	}
	wg.Wait()
	close(errs)
	close(counts)

	for err := range errs {
		if err != nil {
			t.Errorf("a concurrent runner failed: %v", err)
		}
	}
	total := 0
	for n := range counts {
		total += n
	}
	if total != 3 {
		t.Errorf("%d migrations applied across 8 runners, want exactly 3", total)
	}
}

func TestUp_AFailingMigrationAppliesNothingFromItAndCanBeRetried(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	ctx := context.Background()
	broken := map[string]string{
		"0001_ok.sql":   "CREATE TABLE ok (id int)",
		"0002_boom.sql": "CREATE TABLE half (id int); INSERT INTO no_such_table VALUES (1)",
	}
	done, err := migratorFor(t, pool, broken).Up(ctx)
	if err == nil || !strings.Contains(err.Error(), "0002_boom") {
		t.Fatalf("err = %v", err)
	}
	if len(done) != 1 {
		t.Errorf("the earlier migration must stay applied, got %d", len(done))
	}
	var halfExists bool
	_ = pool.QueryRow(ctx, "SELECT to_regclass('half') IS NOT NULL").Scan(&halfExists)
	if halfExists {
		t.Error("a failed migration left its first statement behind: it must be all or nothing")
	}

	fixed := map[string]string{"0001_ok.sql": broken["0001_ok.sql"], "0002_boom.sql": "CREATE TABLE half (id int)"}
	// The failed file was never recorded, so editing it is allowed and the retry applies it.
	done, err = migratorFor(t, pool, fixed).Up(ctx)
	if err != nil || len(done) != 1 {
		t.Errorf("retry applied %d, %v", len(done), err)
	}
}

func TestUp_RefusesAnEditedMigration(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	ctx := context.Background()
	if _, err := migratorFor(t, pool, map[string]string{"0001_a.sql": "CREATE TABLE a (id int)"}).Up(ctx); err != nil {
		t.Fatal(err)
	}

	edited := migratorFor(t, pool, map[string]string{"0001_a.sql": "CREATE TABLE a (id int, extra text)"})
	if _, err := edited.Up(ctx); err == nil || !strings.Contains(err.Error(), "edited after it was applied") {
		t.Errorf("Up err = %v", err)
	}
	if _, err := edited.Status(ctx); err == nil || !strings.Contains(err.Error(), "edited after it was applied") {
		t.Errorf("Status err = %v", err)
	}
}

func TestUp_RefusesWhenTheDatabaseIsNewerThanTheBinary(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	ctx := context.Background()
	two := map[string]string{"0001_a.sql": "CREATE TABLE a (id int)", "0002_b.sql": "CREATE TABLE b (id int)"}
	if _, err := migratorFor(t, pool, two).Up(ctx); err != nil {
		t.Fatal(err)
	}
	older := migratorFor(t, pool, map[string]string{"0001_a.sql": two["0001_a.sql"]})
	if _, err := older.Up(ctx); err == nil || !strings.Contains(err.Error(), "older than the database") {
		t.Errorf("err = %v; an old binary must not run against a newer schema", err)
	}
}

func TestConnect_NeverLeaksThePasswordInErrors(t *testing.T) {
	for _, u := range []string{
		"postgres://nora:SECRETPASS@127.0.0.1:1/nora?sslmode=disable", // nothing listens
		"postgres://nora:SECRETPASS@host with spaces:5432/nora",       // unparsable
		"not-a-url-SECRETPASS",
	} {
		_, err := postgres.Connect(context.Background(), u)
		if err == nil {
			t.Fatalf("%q should fail", u)
		}
		if strings.Contains(err.Error(), "SECRETPASS") {
			t.Errorf("the password leaked: %v", err)
		}
	}
}

func TestMigrations_ManyStatementsInOneFileWork(t *testing.T) {
	pool, _ := pgtest.NewDB(t)
	var stmts []string
	for i := 0; i < 20; i++ {
		stmts = append(stmts, fmt.Sprintf("CREATE TABLE t%d (id int);", i))
	}
	if _, err := migratorFor(t, pool, map[string]string{"0001_many.sql": strings.Join(stmts, "\n")}).Up(context.Background()); err != nil {
		t.Fatal(err)
	}
}
