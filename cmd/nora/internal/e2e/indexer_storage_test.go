package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/redis/go-redis/v9"

	"github.com/LoopRail/nora/cmd/nora/internal/cli"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/ledger/ledgertest"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
	"github.com/LoopRail/nora/pkg/vault/vaulttest"
)

// storageConfig is an indexer config for the Anvil chain with transfer storage on.
// ledgerURL, if not empty, turns the ledger on pointing at it.
func storageConfig(t *testing.T, d *devChain, token common.Address, redisAddr, health, databaseURL string, storeTransfers bool, ledgerURL string) string {
	t.Helper()
	ledgerSection := "ledger: {enabled: false}"
	if ledgerURL != "" {
		ledgerSection = fmt.Sprintf("ledger: {enabled: true, host: \"%s\", api_key: k}", ledgerURL)
	}
	cfg := fmt.Sprintf(`
env: {environment: dev, network: testnet}
server: {port: 8080, host: 127.0.0.1}
chain:
  anvil:
    chain_id: %d
    network_type: evm
    rpc: {http: %s, wss: %s}
    confirmations: 2
    tokens:
      - {symbol: USDC, address: "%s", decimals: 6}
indexer: {health_addr: "%s", log_level: error, store_transfers: %v}
storage:
  redis: {redis_addr: "%s"}
  database: {database_url: "%s"}
%s
`, anvilChainID, d.HTTPURL, d.WSURL, token.Hex(), health, storeTransfers, redisAddr, databaseURL, ledgerSection)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The real `nora indexer`: with store_transfers on it records deposits in Postgres, and it
// starts watching wallets that are in the database but were never put in the registry.
func TestIndexerCommand_StoresDepositsAndWatchesWalletsFromTheDatabase(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	tk.mint(addrOf(devKeys[1]), usdc(500))

	pool, dbURL := pgtest.NewDB(t)
	if _, err := postgres.MigrateUp(context.Background(), pool); err != nil {
		t.Fatal(err)
	}

	// A master and a wallet exist in Postgres, created by "another process": nothing has
	// told the indexer's registry about them.
	repo := postgres.NewWalletStore(pool)
	master, err := repo.CreateMaster(context.Background(), domain.NewMasterWallet{
		Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.EnableChain(context.Background(), master.ID, anvilChainID); err != nil {
		t.Fatal(err)
	}
	seeds := wallet.NewVaultSeeds(vaulttest.NewMemory(map[string]map[string]any{"nora/acme": {"mnemonic": svcMnemonic}}), "")
	derive, err := seeds.Deriver(context.Background(), "nora/acme", domain.EVM)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.CreateWallet(context.Background(), domain.NewWallet{MasterID: master.ID, OwnerRef: "user-1"}, derive)
	if err != nil {
		t.Fatal(err)
	}

	if err := repo.SetLedgerBalance(context.Background(), w.ID, "USDC", "bln_user-1"); err != nil {
		t.Fatal(err)
	}
	blnkSrv := ledgertest.New(t)

	mr := miniredis.RunT(t)
	health := freeAddr(t)
	e := &e2eEnv{redis: mr, configPath: storageConfig(t, d, tk.Addr, mr.Addr(), health, dbURL, true, blnkSrv.URL), healthAddr: health}
	stop := e.run(t, "indexer")

	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rc.Close()
	registry := persistence.NewRedisAddressStore(rc)
	waitFor(t, 15*time.Second, "the start-up sync to put the database's wallet in the registry", func() bool {
		ok, _ := registry.HasAddress(context.Background(), anvilChainID, w.Address)
		return ok
	})
	var status struct {
		Chains []struct {
			State     string `json:"state"`
			HeadBlock uint64 `json:"head_block"`
		} `json:"chains"`
	}
	waitFor(t, 15*time.Second, "the indexer to be scanning", func() bool {
		return getJSON(t, "http://"+health+"/api/status", &status) && len(status.Chains) == 1 && status.Chains[0].State == "scanning" && status.Chains[0].HeadBlock > 0
	})

	rcpt := tk.transfer(devKeys[1], common.HexToAddress(w.Address), usdc(42.5))
	transfers := postgres.NewTransferStore(pool)
	var got domain.Transfer
	waitFor(t, 15*time.Second, "the deposit to be recorded in Postgres", func() bool {
		tr, err := transfers.GetTransfer(context.Background(), anvilChainID, rcpt.TxHash.Hex(), rcpt.Logs[0].Index)
		got = tr
		return err == nil
	})
	if got.WalletID != w.ID || got.Amount.Int64() != 42_500_000 || got.Symbol != "USDC" || got.Status != domain.TransferPending {
		t.Errorf("recorded = %+v", got)
	}

	// The production confirmation tracker (10s tick) promotes the same row.
	d.mine(1)
	waitFor(t, 30*time.Second, "the deposit to be confirmed in Postgres", func() bool {
		tr, err := transfers.GetTransfer(context.Background(), anvilChainID, rcpt.TxHash.Hex(), rcpt.Logs[0].Index)
		return err == nil && tr.Status == domain.TransferConfirmed
	})
	var n int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM transfers`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows, want 1", n)
	}

	// The running indexer hands the confirmed deposit to the ledger by itself.
	waitFor(t, 30*time.Second, "the deposit to be credited to the ledger", func() bool {
		tr, err := transfers.GetTransfer(context.Background(), anvilChainID, rcpt.TxHash.Hex(), rcpt.Logs[0].Index)
		return err == nil && tr.Credited()
	})
	txns := blnkSrv.Transactions()
	if len(txns) != 1 || txns[0].Destination != "bln_user-1" || txns[0].Source != "@world" || txns[0].PreciseAmount != "42500000" || txns[0].Precision != 1_000_000 {
		t.Errorf("ledger transactions = %+v", txns)
	}

	if err := stop(); err != nil {
		t.Fatalf("indexer exit: %v", err)
	}
}

// exits runs a command and reports whether it returned by itself within d (it was not asked to stop).
func exits(t *testing.T, cfgPath string, d time.Duration, args ...string) bool {
	t.Helper()
	c := cli.New()
	root := c.Root
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetArgs(append(args, "-c", cfgPath))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _ = root.ExecuteContext(ctx); c.Close(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
		return false
	}
}

func TestIndexerCommand_RefusesToStartWhenItCannotStoreDeposits(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	_, freshURL := pgtest.NewDB(t) // reachable, but never migrated

	for name, dbURL := range map[string]string{
		"a database that cannot be reached": "postgres://nora:nora@127.0.0.1:1/nora?sslmode=disable",
		"a schema that is behind":           freshURL,
	} {
		mr := miniredis.RunT(t)
		health := freeAddr(t)
		cfg := storageConfig(t, d, tk.Addr, mr.Addr(), health, dbURL, true, "")
		if !exits(t, cfg, 20*time.Second, "indexer") {
			t.Errorf("%s: the indexer kept running; it must refuse rather than skip storing deposits", name)
		}
		if getJSON(t, "http://"+health+"/api/status", &struct{}{}) {
			t.Errorf("%s: the health server came up", name)
		}
	}
}

func TestIndexerCommand_WithStorageOffItNeverTouchesTheDatabase(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	mr := miniredis.RunT(t)
	health := freeAddr(t)
	// The database is unreachable, but storing is off: the indexer runs as it always has.
	cfg := storageConfig(t, d, tk.Addr, mr.Addr(), health, "postgres://nora:nora@127.0.0.1:1/nora?sslmode=disable", false, "")
	e := &e2eEnv{redis: mr, configPath: cfg, healthAddr: health}
	stop := e.run(t, "indexer")

	var status struct {
		Chains []struct {
			State string `json:"state"`
		} `json:"chains"`
	}
	waitFor(t, 15*time.Second, "the indexer to run without a database", func() bool {
		return getJSON(t, "http://"+health+"/api/status", &status) && len(status.Chains) == 1 && status.Chains[0].State == "scanning"
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}
