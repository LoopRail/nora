package e2e

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/cmd/nora/internal/cli"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
)

func dbConfig(t *testing.T, databaseURL string) string {
	t.Helper()
	cfg := `
env: {environment: dev, network: testnet}
server: {port: 8080, host: 127.0.0.1}
chain:
  base_test:
    chain_id: 31337
    network_type: evm
    rpc: {http: "http://127.0.0.1:1"}
    confirmations: 2
    tokens: [{symbol: USDC, address: "` + testUSDC + `", decimals: 6}]
indexer: {health_addr: "127.0.0.1:0", log_level: error}
storage:
  redis: {redis_addr: "127.0.0.1:1"}   # a dead Redis: db commands must not need it
  database: {database_url: "` + databaseURL + `"}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDB_StatusMigrateStatusRoundTrip(t *testing.T) {
	_, dbURL := pgtest.NewDB(t)
	cfg := dbConfig(t, dbURL)

	out, _, err := runWallet(t, cfg, "db", "status")
	if err != nil || !strings.Contains(out, "pending  0001_wallets") || !strings.Contains(out, "0 applied, 3 pending") {
		t.Fatalf("fresh status: %q, %v", out, err)
	}

	out, _, err = runWallet(t, cfg, "db", "migrate")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"applied  0001_wallets", "applied  0002_wallet_ledger_balances", "applied  0003_transfers"} {
		if !strings.Contains(out, want) {
			t.Errorf("migrate output missing %q:\n%s", want, out)
		}
	}

	out, _, err = runWallet(t, cfg, "db", "migrate")
	if err != nil || !strings.Contains(out, "nothing to do") {
		t.Errorf("a second migrate must be a no-op: %q, %v", out, err)
	}

	out, _, err = runWallet(t, cfg, "db", "status", "--check")
	if err != nil || !strings.Contains(out, "3 applied, 0 pending") {
		t.Errorf("status after migrating: %q, %v", out, err)
	}
}

func TestDB_StatusCheckFailsWhileMigrationsArePending(t *testing.T) {
	_, dbURL := pgtest.NewDB(t)
	_, _, err := runWallet(t, dbConfig(t, dbURL), "db", "status", "--check")
	if err == nil || !strings.Contains(err.Error(), "nora db migrate") {
		t.Errorf("err = %v; --check must fail a deploy that skipped migrations", err)
	}
}

func TestDB_ErrorsNeverContainThePassword(t *testing.T) {
	_, dbURL := pgtest.NewDB(t)
	u, _ := url.Parse(dbURL)

	wrong := *u
	wrong.User = url.UserPassword(u.User.Username(), "WRONGPASSWORD")
	unreachable := "postgres://nora:WRONGPASSWORD@127.0.0.1:1/nora?sslmode=disable"

	for name, target := range map[string]string{"wrong password": wrong.String(), "unreachable": unreachable} {
		for _, sub := range []string{"migrate", "status"} {
			out, errOut, err := runWallet(t, dbConfig(t, target), "db", sub)
			if err == nil {
				t.Errorf("%s/%s: expected a failure", name, sub)
				continue
			}
			for _, s := range []string{out, errOut, err.Error()} {
				if strings.Contains(s, "WRONGPASSWORD") {
					t.Errorf("%s/%s: the password leaked: %s", name, sub, s)
				}
			}
		}
	}
}

func TestDB_CommandRegisteredAndNeedsNoRedis(t *testing.T) {
	root := cli.New().Root
	for _, args := range [][]string{{"db", "migrate"}, {"db", "status"}} {
		c, _, err := root.Find(args)
		if err != nil || !app.SkipsRedis(c) {
			t.Errorf("%v must be registered and skip Redis: %v", args, err)
		}
	}
}
