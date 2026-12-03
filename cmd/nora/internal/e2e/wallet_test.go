package e2e

import (
	"bytes"
	"context"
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

const (
	devKey     = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	devAddress = "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"
)

// vaultFor serves KV v2 secrets under mount "secret" and requires token "tok".
func vaultFor(t *testing.T, secrets map[string]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, ok := secrets[strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func walletConfig(t *testing.T, vaultAddr string, vaultEnabled bool, masterSection string) string {
	t.Helper()
	enabled := "false"
	if vaultEnabled {
		enabled = "true"
	}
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
  vault: {enabled: ` + enabled + `, address: "` + vaultAddr + `", token: "tok"}
` + masterSection
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runWallet(t *testing.T, cfgPath string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := cli.New().Root
	root.SilenceUsage, root.SilenceErrors = true, true
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetArgs(append(args, "-c", cfgPath))
	err = root.ExecuteContext(context.Background())
	return out.String(), errb.String(), err
}

const masterSection = `wallet:
  master: {secret_path: nora/master-wallet}
`

func TestWalletAddress_ReadsMasterKeyFromVaultAndPrintsOnlyTheAddress(t *testing.T) {
	srv := vaultFor(t, map[string]map[string]any{"nora/master-wallet": {"private_key": devKey}})
	out, errOut, err := runWallet(t, walletConfig(t, srv.URL, true, masterSection), "wallet", "address")
	if err != nil {
		t.Fatalf("err = %v (stderr: %s)", err, errOut)
	}
	if strings.TrimSpace(out) != devAddress {
		t.Errorf("stdout = %q, want exactly the address (logs must not pollute it)", out)
	}
	for _, s := range []string{out, errOut} {
		if strings.Contains(s, devKey) {
			t.Error("the private key leaked into command output")
		}
	}
	// Logs exist, and they went to stderr rather than stdout.
	if !strings.Contains(errOut, "loading config") {
		t.Errorf("expected log lines on stderr, got %q", errOut)
	}
}

func TestWalletAddress_WorksWithoutRedis(t *testing.T) {
	// The config points at a dead Redis; the wallet command must not need it.
	srv := vaultFor(t, map[string]map[string]any{"nora/master-wallet": {"private_key": devKey}})
	if _, _, err := runWallet(t, walletConfig(t, srv.URL, true, masterSection), "wallet", "address"); err != nil {
		t.Errorf("wallet address required redis: %v", err)
	}
}

func TestWalletAddress_HonoursConfiguredFieldNamesAndMnemonic(t *testing.T) {
	srv := vaultFor(t, map[string]map[string]any{"ops/hot": {"hot_key": "0x" + devKey, "seed": "test test test test test test test test test test test junk"}})
	section := `wallet:
  master: {secret_path: ops/hot, private_key_field: hot_key, mnemonic_field: seed}
`
	out, errOut, err := runWallet(t, walletConfig(t, srv.URL, true, section), "wallet", "address")
	if err != nil || strings.TrimSpace(out) != devAddress {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if !strings.Contains(errOut, "hd mnemonic: loaded") {
		t.Errorf("stderr = %q", errOut)
	}
	if strings.Contains(errOut+out, "junk") {
		t.Error("mnemonic leaked into output")
	}
}

func TestWalletAddress_Failures(t *testing.T) {
	srv := vaultFor(t, map[string]map[string]any{
		"nora/master-wallet": {"private_key": "SECRET-NOT-HEX"},
		"nora/no-key":        {"other": "x"},
	})
	tests := []struct {
		name    string
		cfg     string
		wantErr string
	}{
		{"master not configured", walletConfig(t, srv.URL, true, ""), "secret_path is not configured"},
		{"vault disabled", walletConfig(t, srv.URL, false, masterSection), "vault is disabled"},
		{"secret missing", walletConfig(t, srv.URL, true, "wallet:\n  master: {secret_path: nora/nope}\n"), "nora/nope"},
		{"field missing", walletConfig(t, srv.URL, true, "wallet:\n  master: {secret_path: nora/no-key}\n"), `field "private_key"`},
		{"bad key", walletConfig(t, srv.URL, true, masterSection), "64 hex characters"},
	}
	for _, tt := range tests {
		out, errOut, err := runWallet(t, tt.cfg, "wallet", "address")
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.wantErr)
		}
		if strings.TrimSpace(out) != "" {
			t.Errorf("%s: stdout must stay empty on failure, got %q", tt.name, out)
		}
		if strings.Contains(err.Error()+errOut, "SECRET-NOT-HEX") {
			t.Errorf("%s: secret leaked", tt.name)
		}
	}
}

func TestWalletAddress_WrongVaultTokenIsAPermissionErrorNotALeak(t *testing.T) {
	srv := vaultFor(t, map[string]map[string]any{"nora/master-wallet": {"private_key": devKey}})
	cfg := strings.Replace(walletConfig(t, srv.URL, true, masterSection), `token: "tok"`, `token: "wrong-token-value"`, 1)
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// The wrong token is rejected while loading RPC references or the secret.
	_, errOut, err := runWallet(t, path, "wallet", "address")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error()+errOut, "wrong-token-value") {
		t.Error("vault token leaked")
	}
}

func TestWalletCommandRegisteredAndSkipsRedis(t *testing.T) {
	root := cli.New().Root
	c, _, err := root.Find([]string{"wallet", "address"})
	if err != nil || c.Name() != "address" {
		t.Fatalf("wallet address not registered: %v", err)
	}
	if !app.SkipsRedis(c) {
		t.Error("wallet subcommands must not require Redis")
	}
	idx, _, _ := root.Find([]string{"indexer"})
	if app.SkipsRedis(idx) {
		t.Error("indexer must still require Redis")
	}
}
