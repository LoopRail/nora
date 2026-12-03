package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/cmd/nora/internal/cli"
)

type blnkStub struct {
	health   func(w http.ResponseWriter)
	ledgers  map[string]string // id -> name
	wantKey  string
	keysSeen []string
}

func (b *blnkStub) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if b.health != nil {
				b.health(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "UP"})
			return
		}
		b.keysSeen = append(b.keysSeen, r.Header.Get("X-Blnk-Key"))
		if r.Header.Get("X-Blnk-Key") != b.wantKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid api key"}`))
			return
		}
		switch {
		case r.URL.Path == "/ledgers":
			var list []map[string]string
			for id, name := range b.ledgers {
				list = append(list, map[string]string{"ledger_id": id, "name": name})
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(r.URL.Path, "/ledgers/"):
			id := strings.TrimPrefix(r.URL.Path, "/ledgers/")
			if name, ok := b.ledgers[id]; ok {
				_ = json.NewEncoder(w).Encode(map[string]string{"ledger_id": id, "name": name})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"ledger not found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ledgerConfig(t *testing.T, ledgerBlock string) string {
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
  redis: {redis_addr: "127.0.0.1:1"}
  database: {database_host: localhost}
` + ledgerBlock
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func ledgerBlock(host, key, ledgerID string) string {
	return "ledger:\n  enabled: true\n  host: " + host + "\n  api_key: " + key + "\n  customer_ledger_id: \"" + ledgerID + "\"\n"
}

func TestLedgerCheck_Succeeds(t *testing.T) {
	stub := &blnkStub{wantKey: "secret-key", ledgers: map[string]string{"ldg_customers": "Customer Wallets"}}
	srv := stub.serve(t)

	out, errOut, err := runWallet(t, ledgerConfig(t, ledgerBlock(srv.URL, "secret-key", "ldg_customers")), "ledger", "check")
	if err != nil {
		t.Fatalf("err = %v (stderr %s)", err, errOut)
	}
	for _, want := range []string{"health: UP", "auth: ok", "ledger: ldg_customers (Customer Wallets)"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+errOut, "secret-key") {
		t.Error("the API key leaked into command output")
	}
	if !strings.Contains(errOut, "loading config") {
		t.Errorf("logs should go to stderr, got %q", errOut)
	}
}

func TestLedgerCheck_WorksWithoutRedis(t *testing.T) {
	stub := &blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "L"}}
	srv := stub.serve(t)
	// redis_addr in the config points at a dead port.
	if _, _, err := runWallet(t, ledgerConfig(t, ledgerBlock(srv.URL, "k", "ldg_1")), "ledger", "check"); err != nil {
		t.Errorf("ledger check required redis: %v", err)
	}
}

func TestLedgerCheck_WithoutALedgerIDStillChecksAuth(t *testing.T) {
	stub := &blnkStub{wantKey: "k", ledgers: map[string]string{"a": "A", "b": "B"}}
	srv := stub.serve(t)
	out, _, err := runWallet(t, ledgerConfig(t, ledgerBlock(srv.URL, "k", "")), "ledger", "check")
	if err != nil || !strings.Contains(out, "auth: ok (2 ledgers visible)") || !strings.Contains(out, "customer_ledger_id is not set") {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

func TestLedgerCheck_Failures(t *testing.T) {
	srv := (&blnkStub{wantKey: "right", ledgers: map[string]string{"ldg_1": "L"}}).serve(t)
	down := (&blnkStub{wantKey: "k", health: func(w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(map[string]string{"status": "DOWN"}) }}).serve(t)

	tests := []struct {
		name    string
		cfg     string
		wantErr string
	}{
		{"wrong key", ledgerConfig(t, ledgerBlock(srv.URL, "WRONG-KEY", "ldg_1")), "rejected the API key"},
		{"wrong key, no ledger id", ledgerConfig(t, ledgerBlock(srv.URL, "WRONG-KEY", "")), "rejected the API key"},
		{"ledger missing", ledgerConfig(t, ledgerBlock(srv.URL, "right", "ldg_nope")), `"ldg_nope" was not found`},
		{"server reports down", ledgerConfig(t, ledgerBlock(down.URL, "k", "")), `status "DOWN"`},
		{"unreachable", ledgerConfig(t, ledgerBlock("http://127.0.0.1:1", "k", "")), "not reachable"},
		{"disabled", ledgerConfig(t, "ledger:\n  enabled: false\n"), "ledger is disabled"},
		{"not configured at all", ledgerConfig(t, ""), "ledger is disabled"},
	}
	for _, tt := range tests {
		out, errOut, err := runWallet(t, tt.cfg, "ledger", "check")
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.wantErr)
			continue
		}
		if strings.Contains(err.Error()+out+errOut, "WRONG-KEY") {
			t.Errorf("%s: the API key leaked", tt.name)
		}
		if strings.Contains(errOut, "Usage:") {
			t.Errorf("%s: runtime failures must not dump usage", tt.name)
		}
	}
}

func TestLedgerCommandRegisteredAndSkipsRedis(t *testing.T) {
	root := cli.New().Root
	c, _, err := root.Find([]string{"ledger", "check"})
	if err != nil || c.Name() != "check" {
		t.Fatalf("ledger check not registered: %v", err)
	}
	if !app.SkipsRedis(c) {
		t.Error("ledger subcommands must not require Redis")
	}
}
