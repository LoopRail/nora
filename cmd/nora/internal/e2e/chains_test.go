package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/consts"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/cmd/nora/internal/cli"
)

const (
	cmdMint   = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	cmdIssuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
)

// networksStub serves just enough Solana JSON-RPC and Horizon REST for the verifier.
func networksStub(t *testing.T, solDecimals int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet { // Horizon
			switch r.URL.Path {
			case "/":
				_ = json.NewEncoder(w).Encode(map[string]any{"network_passphrase": consts.StellarPassphraseTestnet, "core_latest_ledger": 77})
			case "/assets":
				_ = json.NewEncoder(w).Encode(map[string]any{"_embedded": map[string]any{"records": []any{map[string]any{"accounts": map[string]any{"authorized": 9}}}}})
			default:
				w.WriteHeader(404)
			}
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		ctx := map[string]any{"slot": 1}
		switch req.Method {
		case "getSlot":
			resp["result"] = 500
		case "getGenesisHash":
			resp["result"] = consts.SolanaGenesisDevnet
		case "getAccountInfo":
			resp["result"] = map[string]any{"context": ctx, "value": map[string]any{"data": []any{"", "base64"}, "executable": false, "lamports": 1, "owner": "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA", "rentEpoch": 0, "space": 82}}
		case "getTokenSupply":
			resp["result"] = map[string]any{"context": ctx, "value": map[string]any{"amount": "1", "decimals": solDecimals, "uiAmount": 0.0, "uiAmountString": "0"}}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "unsupported"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func chainsConfig(t *testing.T, d *devChain, tokenAddr string, stub *httptest.Server, extra string) string {
	t.Helper()
	cfg := fmt.Sprintf(`
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  anvil:
    chain_id: %d
    network_type: evm
    rpc: {http: "%s", wss: "%s"}
    confirmations: 1
    tokens: [{symbol: USDC, address: "%s", decimals: 6}]
  sol:
    chain_id: 800000000
    network_type: svm
    rpc: {http: "%s"}
    confirmations: 32
    tokens: [{symbol: USDC, address: "%s", decimals: 6}]
  stellar:
    chain_id: 800000100
    network_type: stellar
    rpc: {http: "%s"}
    confirmations: 1
    tokens: [{symbol: USDC, address: "%s", decimals: 7}]
%s
indexer: {health_addr: ":1", log_level: error}
storage:
  redis: {redis_addr: "127.0.0.1:1"}
  database: {database_host: d}
`, anvilChainID, d.HTTPURL, d.WSURL, tokenAddr, stub.URL, cmdMint, stub.URL, cmdIssuer, extra)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChainsCheck_AllThreeNetworkTypesPass(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	out, errOut, err := runWallet(t, chainsConfig(t, d, tk.Addr.Hex(), networksStub(t, 6), ""), "chains", "check")
	if err != nil {
		t.Fatalf("err = %v\nstdout:\n%s\nstderr:\n%s", err, out, errOut)
	}
	for _, want := range []string{
		"anvil (evm, chain 31337)", "sol (svm, chain 800000000)", "stellar (stellar, chain 800000100)",
		"ok    chain id", "ok    cluster", "ok    network", "9 holders", "3 chain(s) checked: 0 failure(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "anvil") > strings.Index(out, "sol (") || strings.Index(out, "sol (") > strings.Index(out, "stellar (") {
		t.Error("chains must be listed in a stable (alphabetical) order")
	}
}

func TestChainsCheck_FailureExitsNonZeroAndNamesTheProblem(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	// The Solana mint reports 9 decimals while the config says 6.
	out, _, err := runWallet(t, chainsConfig(t, d, tk.Addr.Hex(), networksStub(t, 9), ""), "chains", "check")
	if err == nil || !strings.Contains(err.Error(), "check(s) failed") {
		t.Fatalf("err = %v; a failed check must make the command fail", err)
	}
	if !strings.Contains(out, "FAIL  token USDC decimals") || !strings.Contains(out, "every amount would be off") {
		t.Errorf("the failure is not explained:\n%s", out)
	}
	if !strings.Contains(out, "ok    chain id") {
		t.Error("the healthy chains must still be reported")
	}
}

func TestChainsCheck_CanBeLimitedToNamedChains(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	cfg := chainsConfig(t, d, tk.Addr.Hex(), networksStub(t, 9), "") // sol is broken...
	out, _, err := runWallet(t, cfg, "chains", "check", "anvil", "stellar", "anvil")
	if err != nil {
		t.Fatalf("...but it was not asked about: %v", err)
	}
	if strings.Contains(out, "sol (") || !strings.Contains(out, "2 chain(s) checked") {
		t.Errorf("selection ignored:\n%s", out)
	}
	if _, _, err := runWallet(t, cfg, "chains", "check", "nope"); err == nil || !strings.Contains(err.Error(), `unknown chain "nope"`) || !strings.Contains(err.Error(), "anvil") {
		t.Errorf("an unknown name must list what is configured, got %v", err)
	}
}

func TestChainsCheck_NeverPrintsRPCKeysEvenWhenEverythingFails(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	cfgText := fmt.Sprintf(`
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  anvil:
    chain_id: %d
    network_type: evm
    rpc: {http: "http://127.0.0.1:1/v2/SECRETKEY-EVM", wss: "ws://127.0.0.1:1/ws/SECRETKEY-WS"}
    confirmations: 1
    tokens: [{symbol: USDC, address: "%s", decimals: 6}]
  sol:
    chain_id: 800000000
    network_type: svm
    rpc: {http: "http://127.0.0.1:1/?api-key=SECRETKEY-SOL"}
    confirmations: 32
    tokens: [{symbol: USDC, address: "%s", decimals: 6}]
  stellar:
    chain_id: 800000100
    network_type: stellar
    rpc: {http: "http://127.0.0.1:1/?key=SECRETKEY-XLM"}
    confirmations: 1
    tokens: [{symbol: USDC, address: "%s", decimals: 7}]
indexer: {health_addr: ":1", log_level: error}
storage:
  redis: {redis_addr: "127.0.0.1:1"}
  database: {database_host: d}
`, anvilChainID, tk.Addr.Hex(), cmdMint, cmdIssuer)
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errOut, err := runWallet(t, path, "chains", "check")
	if err == nil {
		t.Fatal("everything is unreachable; the command must fail")
	}
	for _, s := range []string{out, errOut, err.Error()} {
		if strings.Contains(s, "SECRETKEY") {
			t.Errorf("an RPC key leaked: %s", s)
		}
	}
	if strings.Count(out, "FAIL") < 3 {
		t.Errorf("each chain should report its failure:\n%s", out)
	}
}

func TestChainsCheck_NeedsNoRedisAndIsRegistered(t *testing.T) {
	root := cli.New().Root
	c, _, err := root.Find([]string{"chains", "check"})
	if err != nil || c.Name() != "check" || !app.SkipsRedis(c) {
		t.Errorf("chains check must be registered and skip Redis: %v", err)
	}
}
