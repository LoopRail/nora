package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gagliardetto/solana-go"

	"github.com/LoopRail/nora/cmd/nora/internal/cli"
)

const (
	stellarChain  = 800000100
	stellarIssuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
	stellarHead   = 4242
	testMint      = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	testUSDC      = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	solChain      = 800000001
	evmChain      = 31337
	solHead       = 1000
	evmHead       = 100
	depositAt     = 950
)

// rpcNode answers the handful of JSON-RPC methods the indexer uses on both
// Solana and Ethereum, serving one confirmed USDC deposit into dstATA.
func rpcNode(t *testing.T, sig solana.Signature, dstATA string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Horizon (Stellar) is a plain REST API.
		if r.Method == http.MethodGet {
			switch {
			case r.URL.Path == "/ledgers":
				_ = json.NewEncoder(w).Encode(map[string]any{"_embedded": map[string]any{"records": []any{map[string]any{"sequence": stellarHead}}}})
			case strings.HasSuffix(r.URL.Path, "/payments"):
				_ = json.NewEncoder(w).Encode(map[string]any{"_embedded": map[string]any{"records": []any{}}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "getSlot":
			resp["result"] = solHead
		case "getSignaturesForAddress":
			resp["result"] = []map[string]any{{
				"signature": sig.String(), "slot": depositAt, "err": nil, "memo": nil, "confirmationStatus": "confirmed",
			}}
		case "getSignatureStatuses":
			resp["result"] = map[string]any{"context": map[string]any{"slot": 1}, "value": []any{nil}}
		case "getTransaction":
			resp["result"] = map[string]any{
				"slot": depositAt,
				"transaction": map[string]any{
					"signatures": []string{sig.String()},
					"message": map[string]any{
						"accountKeys": []any{}, "recentBlockhash": "11111111111111111111111111111111",
						"instructions": []any{map[string]any{
							"program": "spl-token", "programId": solana.TokenProgramID.String(), "stackHeight": nil,
							"parsed": map[string]any{"type": "transferChecked", "info": map[string]any{
								"source": "SenderTokenAccount11111111111111111111111111", "destination": dstATA,
								"authority": "SenderWallet111111111111111111111111111111", "mint": testMint,
								"tokenAmount": map[string]any{"amount": "2500000", "decimals": 6},
							}},
						}},
					},
				},
				"meta": map[string]any{"err": nil, "fee": 5000, "preBalances": []any{}, "postBalances": []any{},
					"innerInstructions": []any{}, "logMessages": []any{}},
			}
		case "eth_blockNumber":
			resp["result"] = fmt.Sprintf("0x%x", evmHead)
		case "eth_getLogs":
			resp["result"] = []any{}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "unsupported " + req.Method}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

type e2eEnv struct {
	redis      *miniredis.Miniredis
	configPath string
	healthAddr string
	owner      solana.PublicKey
	ata        solana.PublicKey
}

func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	mr := miniredis.RunT(t)
	owner := solana.NewWallet().PublicKey()
	ata, _, err := solana.FindAssociatedTokenAddress(owner, solana.MustPublicKeyFromBase58(testMint))
	if err != nil {
		t.Fatal(err)
	}
	node := rpcNode(t, solana.Signature{7}, ata.String())
	health := freeAddr(t)

	cfg := fmt.Sprintf(`
env:
  environment: dev
  network: testnet
server:
  port: 8080
  host: 127.0.0.1
chain:
  sol_test:
    chain_id: %d
    network_type: svm
    rpc:
      http: %s
    confirmations: 32
    tokens:
      - symbol: USDC
        address: "%s"
        decimals: 6
  base_test:
    chain_id: %d
    network_type: evm
    rpc:
      http: %s
    confirmations: 2
    tokens:
      - symbol: USDC
        address: "%s"
        decimals: 6
        permit: eip2612
  stellar_test:
    chain_id: %d
    network_type: stellar
    rpc:
      http: %s
    confirmations: 1
    tokens:
      - symbol: USDC
        address: "%s"
        decimals: 7
indexer:
  health_addr: "%s"
  log_level: error
  log_json: false
storage:
  redis:
    redis_addr: %s
  database:
    database_host: localhost
    database_port: 5432
    database_name: nora
    database_user: nora
    database_password: nora
`, solChain, node.URL, testMint, evmChain, node.URL, testUSDC, stellarChain, node.URL, stellarIssuer, health, mr.Addr())

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Cursors already initialised, and one watched address per chain.
	mr.HSet(fmt.Sprintf("chain:%d", solChain), "last_block", "900")
	mr.HSet(fmt.Sprintf("chain:%d", evmChain), "last_block", fmt.Sprint(evmHead))
	mr.SAdd(fmt.Sprintf("watched:%d", solChain), owner.String())
	mr.SAdd(fmt.Sprintf("watched:%d", evmChain), "0x00000000000000000000000000000000000000aa")
	mr.SAdd(fmt.Sprintf("watched:%d", stellarChain), "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN")

	return &e2eEnv{redis: mr, configPath: path, healthAddr: health, owner: owner, ata: ata}
}

// run executes the real cobra root command and returns a stop function that
// cancels it and waits for a clean exit.
func (e *e2eEnv) run(t *testing.T, args ...string) (stop func() error) {
	t.Helper()
	c := cli.New()
	root := c.Root
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetArgs(append(args, "-c", e.configPath))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := root.ExecuteContext(ctx)
		c.Close()
		done <- err
	}()
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("indexer did not shut down within 10s")
			return nil
		}
	}
}

func getJSON(t *testing.T, url string, out any) bool {
	resp, err := http.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return json.Unmarshal(body, out) == nil
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestE2E_IndexerDetectsDepositServesStatusAndShutsDownCleanly(t *testing.T) {
	e := newE2EEnv(t)
	stop := e.run(t, "indexer")

	// Health server comes up and reports both chains.
	var status struct {
		Network string `json:"network"`
		Chains  []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"chains"`
	}
	waitUntil(t, "all three chains on /api/status", func() bool {
		return getJSON(t, "http://"+e.healthAddr+"/api/status", &status) && len(status.Chains) == 3
	})
	if status.Network != "testnet" {
		t.Errorf("network = %q", status.Network)
	}

	// The Solana deposit is detected, persisted as pending, and the cursor moves to head.
	pendingKey := fmt.Sprintf("chain:%d:pending", solChain)
	waitUntil(t, "pending deposit in redis", func() bool {
		keys, _ := e.redis.HKeys(pendingKey)
		return len(keys) == 1
	})
	keys, _ := e.redis.HKeys(pendingKey)
	var ev struct {
		To        string `json:"to"`
		Amount    int64  `json:"amount"`
		Status    string `json:"status"`
		Direction string `json:"direction"`
		BlockNum  uint64 `json:"block_num"`
	}
	if err := json.Unmarshal([]byte(e.redis.HGet(pendingKey, keys[0])), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.To != e.owner.String() || ev.Amount != 2500000 || ev.Status != "pending" || ev.Direction != "incoming" || ev.BlockNum != depositAt {
		t.Errorf("stored event = %+v", ev)
	}

	var health map[string]string
	if !getJSON(t, "http://"+e.healthAddr+"/health", &health) || health["status"] != "ok" {
		t.Errorf("/health = %v", health)
	}

	if err := stop(); err != nil {
		t.Fatalf("indexer returned %v", err)
	}

	// Stellar started at the head ledger and persisted its cursor on shutdown.
	wantCursor := fmt.Sprint(uint64(stellarHead+1)<<32 - 1)
	if got := e.redis.HGet(fmt.Sprintf("chain:%d", stellarChain), "last_block"); got != wantCursor {
		t.Errorf("stellar cursor = %q, want %s", got, wantCursor)
	}

	// Shutdown flushed the cursor.
	if got := e.redis.HGet(fmt.Sprintf("chain:%d", solChain), "last_block"); got != fmt.Sprint(solHead) {
		t.Errorf("persisted slot = %q, want %d", got, solHead)
	}
}

func TestE2E_ResetFlagClearsChainState(t *testing.T) {
	e := newE2EEnv(t)
	// Stale state from a previous run.
	pendingKey := fmt.Sprintf("chain:%d:pending", evmChain)
	e.redis.HSet(pendingKey, "0xstale:0", `{"tx_hash":"0xstale","amount":"1"}`)
	e.redis.HSet(fmt.Sprintf("chain:%d", evmChain), "last_block", "5")

	stop := e.run(t, "indexer", "--reset")
	waitUntil(t, "evm cursor re-initialised at head", func() bool {
		return e.redis.HGet(fmt.Sprintf("chain:%d", evmChain), "last_block") == fmt.Sprint(evmHead)
	})
	if keys, _ := e.redis.HKeys(pendingKey); len(keys) != 0 {
		t.Errorf("stale pending survived --reset: %v", keys)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestE2E_FailsFastWhenRedisIsUnavailable(t *testing.T) {
	e := newE2EEnv(t)
	e.redis.Close()

	c := cli.New()
	root := c.Root
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetArgs([]string{"indexer", "-c", e.configPath})

	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(context.Background()) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error when redis is down")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not fail fast")
	}
}

func TestE2E_MissingConfigFileIsReported(t *testing.T) {
	root := cli.New().Root
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetArgs([]string{"indexer", "-c", filepath.Join(t.TempDir(), "nope.yaml")})
	if err := root.ExecuteContext(context.Background()); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("err = %v", err)
	}
}

func TestRootCmd_RegistersCommandsAndFlags(t *testing.T) {
	root := cli.New().Root
	for _, name := range []string{"indexer", "api", "watch"} {
		if c, _, err := root.Find([]string{name}); err != nil || c.Name() != name {
			t.Errorf("command %q not registered: %v", name, err)
		}
	}
	idx, _, _ := root.Find([]string{"indexer"})
	if idx.Flags().Lookup("reset") == nil {
		t.Error("indexer --reset flag missing")
	}
	if f := root.PersistentFlags().Lookup("config"); f == nil || f.Shorthand != "c" || f.DefValue != "config/config.dev.yaml" {
		t.Errorf("config flag = %+v", f)
	}
}

func TestE2E_MigratesLegacySolanaChainIDOnStartup(t *testing.T) {
	e := newE2EEnv(t)
	// State written by an older version under Solana mainnet's former id (1).
	e.redis.SAdd("watched:1", e.owner.String())
	e.redis.HSet("chain:1", "last_block", "900")
	e.redis.HSet("chain:1:pending", "legacy:0", `{"tx_hash":"legacy","log_index":0,"chain_id":1,"amount":1}`)
	// The new id starts empty, as it would on a real upgrade.
	e.redis.Del(fmt.Sprintf("watched:%d", solChain))
	e.redis.Del(fmt.Sprintf("chain:%d", solChain))

	stop := e.run(t, "indexer")
	waitUntil(t, "legacy state migrated", func() bool {
		keys, _ := e.redis.HKeys(fmt.Sprintf("chain:%d:pending", solChain))
		return len(keys) >= 1
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	for _, old := range []string{"watched:1", "chain:1", "chain:1:pending"} {
		if e.redis.Exists(old) {
			t.Errorf("%s was not migrated", old)
		}
	}
	raw := e.redis.HGet(fmt.Sprintf("chain:%d:pending", solChain), "legacy:0")
	if !strings.Contains(raw, fmt.Sprintf(`"chain_id":%d`, solChain)) {
		t.Errorf("pending chain_id not rewritten: %s", raw)
	}
}

func TestE2E_InvalidChainRegistryIsRejectedAtStartup(t *testing.T) {
	e := newE2EEnv(t)
	raw, _ := os.ReadFile(e.configPath)
	bad := strings.Replace(string(raw), fmt.Sprintf("chain_id: %d", solChain), "chain_id: 1", 1)
	if err := os.WriteFile(e.configPath, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}

	root := cli.New().Root
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetArgs([]string{"indexer", "-c", e.configPath})
	if err := root.ExecuteContext(context.Background()); err == nil || !strings.Contains(err.Error(), "reserved range") {
		t.Errorf("err = %v", err)
	}
}
