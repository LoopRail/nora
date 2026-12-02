package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// The whole product, the way an operator runs it: a config file, `nora watch add`,
// `nora indexer`, the HTTP status API, a real chain, and a graceful shutdown.
// Nothing here is shortened: it uses the production polling and confirmation timings.
func TestRealChain_FullIndexerCommand(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	payer, alice := devKeys[1], addrOf(devKeys[2])
	tk.mint(addrOf(payer), usdc(500))

	mr := miniredis.RunT(t)
	health := freeAddr(t)
	cfg := fmt.Sprintf(`
env: {environment: dev, network: testnet}
server: {port: 8080, host: 127.0.0.1}
chain:
  anvil:
    chain_id: %d
    network_type: evm
    rpc:
      http: %s
      wss: %s
    confirmations: 2
    tokens:
      - {symbol: USDC, address: "%s", decimals: 6}
indexer: {health_addr: "%s", log_level: error}
storage:
  redis: {redis_addr: "%s"}
  database: {database_host: localhost}
`, anvilChainID, d.HTTPURL, d.WSURL, tk.Addr.Hex(), health, mr.Addr())
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Register the address with the real CLI (checksummed, as a user would paste it).
	if _, _, err := runWallet(t, cfgPath, "watch", "add", fmt.Sprint(anvilChainID), alice.Hex()); err != nil {
		t.Fatalf("watch add: %v", err)
	}
	out, _, err := runWallet(t, cfgPath, "watch", "list", fmt.Sprint(anvilChainID))
	if err != nil || !strings.Contains(out, strings.ToLower(alice.Hex())) {
		t.Fatalf("watch list = %q, %v; the address should be stored lower-cased", out, err)
	}

	// 2. Start the real indexer.
	e := &e2eEnv{redis: mr, configPath: cfgPath, healthAddr: health}
	stop := e.run(t, "indexer")

	var status struct {
		Chains []struct {
			Name       string `json:"name"`
			State      string `json:"state"`
			HeadBlock  uint64 `json:"head_block"`
			SyncStatus string `json:"sync_status"`
		} `json:"chains"`
	}
	waitFor(t, 15*time.Second, "the indexer to report the chain as scanning", func() bool {
		return getJSON(t, "http://"+health+"/api/status", &status) && len(status.Chains) == 1 &&
			status.Chains[0].State == "scanning" && status.Chains[0].HeadBlock > 0
	})

	// 3. A real deposit.
	rcpt := tk.transfer(payer, alice, usdc(42.5))
	pendingKey := fmt.Sprintf("chain:%d:pending", anvilChainID)
	waitFor(t, 15*time.Second, "the deposit to be saved as pending in Redis", func() bool {
		keys, _ := mr.HKeys(pendingKey)
		return len(keys) == 1
	})
	keys, _ := mr.HKeys(pendingKey)
	var ev struct {
		TxHash    string `json:"tx_hash"`
		To        string `json:"to"`
		From      string `json:"from"`
		Amount    int64  `json:"amount"`
		BlockNum  uint64 `json:"block_num"`
		BlockHash string `json:"block_hash"`
		Direction string `json:"direction"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal([]byte(mr.HGet(pendingKey, keys[0])), &ev); err != nil {
		t.Fatal(err)
	}
	want := struct {
		tx, to, from, dir, status string
		amount, block             int64
	}{rcpt.TxHash.Hex(), strings.ToLower(alice.Hex()), strings.ToLower(addrOf(payer).Hex()), "incoming", "pending", 42_500_000, rcpt.BlockNumber.Int64()}
	if ev.TxHash != want.tx || ev.To != want.to || ev.From != want.from || ev.Direction != want.dir ||
		ev.Status != want.status || ev.Amount != want.amount || int64(ev.BlockNum) != want.block || ev.BlockHash != rcpt.BlockHash.Hex() {
		t.Errorf("stored event = %+v\nwant %+v (block hash %s)", ev, want, rcpt.BlockHash.Hex())
	}

	// 4. The chain reaches the required depth; the production tracker (10s tick) confirms it.
	d.mine(1)
	waitFor(t, 25*time.Second, "the confirmation tracker to clear the pending deposit", func() bool {
		k, _ := mr.HKeys(pendingKey)
		return len(k) == 0
	})

	// 5. The dashboard's view of the world agrees with the chain. With a WebSocket endpoint the
	// head is refreshed by the 30s safety-net scan, so allow for one full tick.
	head := d.head()
	waitFor(t, 45*time.Second, "the status API to catch up with the chain head", func() bool {
		return getJSON(t, "http://"+health+"/api/status", &status) && status.Chains[0].HeadBlock >= head && status.Chains[0].SyncStatus == "synced"
	})

	// 6. Graceful shutdown flushes the cursor, so a restart resumes from here.
	if err := stop(); err != nil {
		t.Fatalf("indexer exit: %v", err)
	}
	cursor, err := strconv.ParseUint(mr.HGet(fmt.Sprintf("chain:%d", anvilChainID), "last_block"), 10, 64)
	if err != nil || cursor < rcpt.BlockNumber.Uint64() {
		t.Errorf("persisted cursor = %d (%v), want at least block %s", cursor, err, rcpt.BlockNumber)
	}
}
