// Package pgtest gives tests a real PostgreSQL. It is for tests only: nothing in a
// running service should import it.
//
// A test binary calls Run from TestMain. The first test that calls NewDB starts one
// throwaway Postgres container (podman or docker) for the whole run, or uses the server
// named by NORA_TEST_DATABASE_URL; a run that never calls NewDB pays nothing. Each test
// gets its own empty database, so tests cannot affect each other. When no Postgres is
// available, tests skip.
package pgtest

import (
	"context"
	"flag"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const image = "docker.io/library/postgres:17-alpine"

var (
	mu        sync.Mutex
	startOnce sync.Once
	stopFn    = func() {}
	adminURL  string // a server we may CREATE DATABASE on; empty when none is available
	why       string // why there is none
)

// Run runs the tests and, afterwards, stops the shared server if a test started one.
func Run(m *testing.M) int {
	if !flag.Parsed() { // testing.Short() needs the flags
		flag.Parse()
	}
	code := m.Run()
	mu.Lock()
	stop := stopFn
	mu.Unlock()
	stop()
	return code
}

func ensureStarted() {
	startOnce.Do(func() {
		stop := start()
		mu.Lock()
		stopFn = stop
		mu.Unlock()
	})
}

func start() (stop func()) {
	if u := os.Getenv("NORA_TEST_DATABASE_URL"); u != "" {
		adminURL = u
		return func() {}
	}
	if testing.Short() {
		why = "skipped with -short"
		return func() {}
	}

	engine := ""
	for _, e := range []string{"podman", "docker"} {
		if _, err := exec.LookPath(e); err == nil {
			engine = e
			break
		}
	}
	if engine == "" {
		why = "no podman or docker to start Postgres (or set NORA_TEST_DATABASE_URL)"
		return func() {}
	}

	name := fmt.Sprintf("nora-pgtest-%d", os.Getpid())
	out, err := exec.Command(engine, "run", "-d", "--rm", "--name", name, "--label", "nora-test=1",
		"-e", "POSTGRES_PASSWORD=nora", "-p", "127.0.0.1::5432", image).CombinedOutput()
	if err != nil {
		why = fmt.Sprintf("cannot start Postgres with %s: %s", engine, strings.TrimSpace(string(out)))
		return func() {}
	}
	stop = func() { _ = exec.Command(engine, "rm", "-f", name).Run() }

	portOut, err := exec.Command(engine, "port", name, "5432/tcp").Output()
	if err != nil {
		why = "cannot find the container's port"
		stop()
		return func() {}
	}
	line := strings.TrimSpace(strings.Split(string(portOut), "\n")[0])
	hostport := line[strings.LastIndex(line, ":")+1:]
	candidate := fmt.Sprintf("postgres://postgres:nora@127.0.0.1:%s/postgres?sslmode=disable", hostport)

	// The image runs a temporary server while it initialises, so wait for a real TCP
	// connection that keeps working, not just for the first answer.
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := pgx.Connect(context.Background(), candidate); err == nil {
			conn.Close(context.Background())
			time.Sleep(500 * time.Millisecond)
			if conn, err = pgx.Connect(context.Background(), candidate); err == nil {
				conn.Close(context.Background())
				adminURL = candidate
				return stop
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	why = "Postgres did not become ready in time"
	stop()
	return func() {}
}

// NewDB creates an empty database for one test and returns a pool on it plus its URL.
// It skips the test when no Postgres is available, and drops the database afterwards.
func NewDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ensureStarted()
	mu.Lock()
	admin, reason := adminURL, why
	mu.Unlock()
	if admin == "" {
		if reason == "" {
			reason = "no Postgres available (did the package call pgtest.Run from TestMain?)"
		}
		t.Skip(reason)
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the test server: %v", err)
	}
	defer conn.Close(ctx)

	name := fmt.Sprintf("t_%d_%d", time.Now().UnixNano()%1_000_000_000, rand.Intn(1_000_000))
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create test database: %v", err)
	}

	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return pool, u.String()
}
