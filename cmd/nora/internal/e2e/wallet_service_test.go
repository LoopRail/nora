package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/vault/vaulttest"
)

const svcMnemonic = "test test test test test test test test test test test junk"

var svcChains = map[string]domain.Chain{
	"base":   {Name: "base", ChainID: 8453, NetworkType: domain.EVM},
	"celo":   {Name: "celo", ChainID: 42220, NetworkType: domain.EVM},
	"solana": {Name: "solana", ChainID: 800_000_001, NetworkType: domain.SVM},
}

// flakyRegistry is a real registry that can be told to fail.
type flakyRegistry struct {
	ports.AddressRegistry
	mu       sync.Mutex
	failAdds bool
}

func (f *flakyRegistry) setFail(v bool) { f.mu.Lock(); f.failAdds = v; f.mu.Unlock() }
func (f *flakyRegistry) AddAddress(ctx context.Context, chainID int64, a string) error {
	f.mu.Lock()
	fail := f.failAdds
	f.mu.Unlock()
	if fail {
		return errors.New("redis is down")
	}
	return f.AddressRegistry.AddAddress(ctx, chainID, a)
}

// failingEnable fails EnableChain for one chain, to leave a master half set up.
type failingEnable struct {
	ports.WalletRepository
	chainID int64
}

func (f failingEnable) EnableChain(ctx context.Context, id string, chain int64) error {
	if chain == f.chainID {
		return errors.New("disk full")
	}
	return f.WalletRepository.EnableChain(ctx, id, chain)
}

type svcFixture struct {
	pool     *pgxpool.Pool
	svc      *application.WalletService
	repo     *postgres.WalletStore
	registry *flakyRegistry
	redis    *miniredis.Miniredis
	secrets  map[string]map[string]any
	hd       *wallet.HD
}

func newSvcFixture(t *testing.T, wrap func(ports.WalletRepository) ports.WalletRepository) svcFixture {
	t.Helper()
	pool, _ := pgtest.NewDB(t)
	if _, err := postgres.MigrateUp(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rc.Close() })

	secrets := map[string]map[string]any{
		"nora/acme":   {"mnemonic": svcMnemonic},
		"nora/globex": {"mnemonic": "legal winner thank year wave sausage worth useful legal winner thank yellow"},
	}
	hd, _ := wallet.NewHD(svcMnemonic)
	repo := postgres.NewWalletStore(pool)
	var r ports.WalletRepository = repo
	if wrap != nil {
		r = wrap(repo)
	}
	reg := &flakyRegistry{AddressRegistry: persistence.NewRedisAddressStore(rc)}
	svc := application.NewWalletService(r, wallet.NewVaultSeeds(vaulttest.NewMemory(secrets), ""), reg, svcChains)
	return svcFixture{pool: pool, svc: svc, repo: repo, registry: reg, redis: mr, secrets: secrets, hd: hd}
}

func (f svcFixture) acme(t *testing.T, chains ...string) domain.MasterWallet {
	t.Helper()
	m, err := f.svc.CreateMaster(context.Background(), application.CreateMasterInput{
		Name: "acme-custody", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme", Chains: chains,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f svcFixture) watched(t *testing.T, chainID int64) []string {
	t.Helper()
	got, err := f.registry.ListAddresses(context.Background(), chainID)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	return got
}

func capturedLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	var mu sync.Mutex
	prev := logger.Get()
	logger.SetGlobal(logger.New(logger.Config{Level: logger.LevelDebug, Writers: []io.Writer{lockedWriter{&mu, &buf}}, JSON: true}))
	t.Cleanup(func() { logger.SetGlobal(prev) })
	return &buf
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

var bg = context.Background()

func TestWalletService_CreateMasterActivatesItsChains(t *testing.T) {
	f := newSvcFixture(t, nil)
	m, err := f.svc.CreateMaster(bg, application.CreateMasterInput{
		Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme",
		Chains: []string{"base", "42220"}, // by name and by chain id
	})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(m.Chains) != "[8453 42220]" || m.Status != domain.MasterActive || m.SchemeID != "v1-evm" {
		t.Errorf("master = %+v", m)
	}
}

func TestWalletService_CreateMasterChecksEverythingBeforeWriting(t *testing.T) {
	f := newSvcFixture(t, nil)
	f.secrets["nora/broken"] = map[string]any{"mnemonic": "definitely not a real mnemonic phrase at all"}
	f.secrets["nora/nofield"] = map[string]any{"other": "x"}
	base := application.CreateMasterInput{Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme", Chains: []string{"base"}}

	for name, mutate := range map[string]func(*application.CreateMasterInput){
		"an unknown chain":                func(in *application.CreateMasterInput) { in.Chains = []string{"base", "polygon"} },
		"an unknown chain id":             func(in *application.CreateMasterInput) { in.Chains = []string{"999"} },
		"a Solana chain on an EVM master": func(in *application.CreateMasterInput) { in.Chains = []string{"base", "solana"} },
		"a secret that is not there":      func(in *application.CreateMasterInput) { in.SecretRef = "nora/missing" },
		"a secret with no mnemonic":       func(in *application.CreateMasterInput) { in.SecretRef = "nora/nofield" },
		"a secret that is not a mnemonic": func(in *application.CreateMasterInput) { in.SecretRef = "nora/broken" },
		"no name":                         func(in *application.CreateMasterInput) { in.Name = "" },
		"Stellar (no HD derivation)":      func(in *application.CreateMasterInput) { in.Network, in.Chains = domain.Stellar, nil },
	} {
		in := base
		mutate(&in)
		_, err := f.svc.CreateMaster(bg, in)
		if err == nil {
			t.Errorf("%s: expected an error", name)
			continue
		}
		if strings.Contains(err.Error(), "not a real mnemonic") {
			t.Errorf("%s: the secret leaked into the error: %v", name, err)
		}
	}
	// Nothing was written by any of those.
	var masters, chains int
	f.pool.QueryRow(bg, `SELECT count(*) FROM master_wallets`).Scan(&masters)
	f.pool.QueryRow(bg, `SELECT count(*) FROM master_chains`).Scan(&chains)
	if masters != 0 || chains != 0 {
		t.Errorf("%d masters and %d chain rows were written by calls that all failed", masters, chains)
	}

	// The user-facing ones are the caller's mistake (400), not our failure.
	for _, in := range []application.CreateMasterInput{
		{Name: "a", ProjectRef: "p", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/missing", Chains: []string{"base"}},
		{Name: "a", ProjectRef: "p", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme", Chains: []string{"polygon"}},
	} {
		if _, err := f.svc.CreateMaster(bg, in); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("err = %v, want ErrInvalid", err)
		}
	}
	// ...and a valid one still works afterwards: nothing was left half-created.
	if _, err := f.svc.CreateMaster(bg, base); err != nil {
		t.Errorf("a valid master after the failures: %v", err)
	}
}

func TestWalletService_ARetiredHalfSetupMasterIsNotLeftBehind(t *testing.T) {
	f := newSvcFixture(t, func(r ports.WalletRepository) ports.WalletRepository { return failingEnable{r, 42220} })
	_, err := f.svc.CreateMaster(bg, application.CreateMasterInput{
		Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme", Chains: []string{"base", "celo"},
	})
	if err == nil || !strings.Contains(err.Error(), "celo") {
		t.Fatalf("err = %v", err)
	}
	// The half-made master was retired, which frees the project's slot for a retry.
	if _, err := f.repo.CreateMaster(bg, domain.NewMasterWallet{Name: "retry", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "other"}); err != nil {
		t.Errorf("the slot must be free again: %v", err)
	}
}

func TestWalletService_CreateWalletDerivesAndStartsWatching(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base", "celo")

	w1, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "user-1"})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := f.hd.Derive(0, domain.EVM)
	if w1.DerivationIndex != 0 || w1.Address != strings.ToLower(string(want.Address)) {
		t.Errorf("wallet = %+v, want address %s", w1, want.Address)
	}
	// An EVM address is the same on every chain the master serves, so it is watched on both.
	for _, chain := range []int64{8453, 42220} {
		if got := f.watched(t, chain); fmt.Sprint(got) != fmt.Sprint([]string{w1.Address}) {
			t.Errorf("chain %d watch list = %v", chain, got)
		}
	}

	// The same person can have more wallets; each is the next index.
	w2, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "user-1", Label: "savings"})
	want2, _ := f.hd.Derive(1, domain.EVM)
	if w2.DerivationIndex != 1 || w2.Address != strings.ToLower(string(want2.Address)) || w2.Label != "savings" {
		t.Errorf("second wallet = %+v", w2)
	}
	if len(f.watched(t, 8453)) != 2 {
		t.Errorf("both wallets must be watched: %v", f.watched(t, 8453))
	}

	if _, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID}); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("a deposit wallet with no owner: %v", err)
	}
	if _, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: "00000000-0000-0000-0000-000000000000", OwnerRef: "u"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("an unknown master: %v", err)
	}
}

func TestWalletService_ConcurrentCreateWalletGivesEveryoneTheirOwnAddress(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base")
	const n = 20
	var wg sync.WaitGroup
	addrs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: fmt.Sprintf("user-%d", i)})
			if err != nil {
				t.Error(err)
				return
			}
			addrs <- w.Address
		}(i)
	}
	wg.Wait()
	close(addrs)
	seen := map[string]bool{}
	for a := range addrs {
		if seen[a] {
			t.Errorf("address %s was handed out twice", a)
		}
		seen[a] = true
	}
	if len(f.watched(t, 8453)) != n {
		t.Errorf("%d watched, want %d", len(f.watched(t, 8453)), n)
	}
}

func TestWalletService_EnableAndDisableChainMoveTheWatchList(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base")
	w, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"})
	if len(f.watched(t, 42220)) != 0 {
		t.Fatal("celo is not enabled yet")
	}

	// Enabling a chain later starts watching the wallets that already exist.
	if err := f.svc.EnableChain(bg, m.ID, "celo"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.watched(t, 42220)) != fmt.Sprint([]string{w.Address}) {
		t.Errorf("celo watch list = %v", f.watched(t, 42220))
	}
	if err := f.svc.EnableChain(bg, m.ID, "celo"); err != nil {
		t.Errorf("enabling twice must be fine: %v", err)
	}

	// Disabling stops watching there, and only there.
	if err := f.svc.DisableChain(bg, m.ID, "celo"); err != nil {
		t.Fatal(err)
	}
	if len(f.watched(t, 42220)) != 0 || len(f.watched(t, 8453)) != 1 {
		t.Errorf("celo %v, base %v", f.watched(t, 42220), f.watched(t, 8453))
	}

	for name, err := range map[string]error{
		"an unknown chain":  f.svc.EnableChain(bg, m.ID, "polygon"),
		"the wrong network": f.svc.EnableChain(bg, m.ID, "solana"),
	} {
		if !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.svc.EnableChain(bg, "00000000-0000-0000-0000-000000000000", "base"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("an unknown master: %v", err)
	}
	if err := f.svc.DisableChain(bg, m.ID, "base"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DisableChain(bg, m.ID, "base"); err != nil {
		// Disabling an already-disabled chain is a no-op on the row, so it must not error.
		t.Errorf("disabling twice: %v", err)
	}
}

func TestWalletService_RetireWalletStopsWatchingIt(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base", "celo")
	w1, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "u1"})
	w2, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "u2"})

	if err := f.svc.RetireWallet(bg, w1.ID); err != nil {
		t.Fatal(err)
	}
	for _, chain := range []int64{8453, 42220} {
		if fmt.Sprint(f.watched(t, chain)) != fmt.Sprint([]string{w2.Address}) {
			t.Errorf("chain %d watch list = %v", chain, f.watched(t, chain))
		}
	}
	if err := f.svc.RetireWallet(bg, "junk"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("an unknown wallet: %v", err)
	}
}

func TestWalletService_RegistryOutageNeverLosesAWalletAndSyncRepairsIt(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base", "celo")
	logs := capturedLogs(t)

	f.registry.setFail(true)
	w, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"})
	if err != nil {
		t.Fatalf("a registry outage must not fail wallet creation (the database is the truth): %v", err)
	}
	if got, err := f.repo.GetWallet(bg, w.ID); err != nil || got.Address != w.Address {
		t.Errorf("the wallet must exist: %v", err)
	}
	if !strings.Contains(logs.String(), "watch list is out of date") || !strings.Contains(logs.String(), "SyncWatchList") {
		t.Errorf("the outage must be logged as an error telling the operator what heals it: %s", logs.String())
	}
	f.registry.setFail(false)
	if len(f.watched(t, 8453)) != 0 {
		t.Fatal("nothing should be watched yet")
	}

	added, err := f.svc.SyncWatchList(bg)
	if err != nil || added != 2 { // one address on each of two chains
		t.Errorf("sync added %d, %v; want 2", added, err)
	}
	for _, chain := range []int64{8453, 42220} {
		if fmt.Sprint(f.watched(t, chain)) != fmt.Sprint([]string{w.Address}) {
			t.Errorf("chain %d after sync = %v", chain, f.watched(t, chain))
		}
	}
	if added, _ := f.svc.SyncWatchList(bg); added != 0 {
		t.Errorf("a second sync must add nothing, added %d", added)
	}
}

func TestWalletService_SyncOnlyAddsAndLeavesManualWatchesAlone(t *testing.T) {
	f := newSvcFixture(t, nil)
	m := f.acme(t, "base")
	w, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"})

	manual := "0x00000000000000000000000000000000000000aa" // `nora watch` adds addresses like this
	f.registry.AddAddress(bg, 8453, manual)
	f.redis.FlushDB() // and the registry loses everything but what we put back
	f.registry.AddAddress(bg, 8453, manual)

	added, err := f.svc.SyncWatchList(bg)
	if err != nil || added != 1 {
		t.Fatalf("added %d, %v", added, err)
	}
	got := f.watched(t, 8453)
	sort.Strings(got)
	if fmt.Sprint(got) != fmt.Sprint([]string{manual, w.Address}) {
		t.Errorf("watch list = %v; the manual address must survive a sync", got)
	}

	// A registry that is down makes Sync fail loudly rather than pretend.
	f.registry.setFail(true)
	f.redis.FlushDB()
	if _, err := f.svc.SyncWatchList(bg); err == nil {
		t.Error("a sync that could not write must return an error")
	}
}

func TestWalletService_ProjectsAreIsolatedByTheirOwnSecrets(t *testing.T) {
	f := newSvcFixture(t, nil)
	acme := f.acme(t, "base")
	globex, err := f.svc.CreateMaster(bg, application.CreateMasterInput{
		Name: "globex", ProjectRef: "globex", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/globex", Chains: []string{"base"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: acme.ID, OwnerRef: "u"})
	g, _ := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: globex.ID, OwnerRef: "u"})
	if a.Address == g.Address || a.DerivationIndex != 0 || g.DerivationIndex != 0 {
		t.Errorf("two projects' first wallets must differ: %s vs %s", a.Address, g.Address)
	}
	// Two masters cannot be pointed at one secret.
	_, err = f.svc.CreateMaster(bg, application.CreateMasterInput{
		Name: "globex-2", ProjectRef: "initech", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/globex", Chains: []string{"base"},
	})
	if !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("a shared secret: %v", err)
	}
}

func TestWalletService_SolanaMasterAndTemporaryWallets(t *testing.T) {
	f := newSvcFixture(t, nil)
	m, err := f.svc.CreateMaster(bg, application.CreateMasterInput{
		Name: "acme-sol", ProjectRef: "acme", Network: domain.SVM, Purpose: domain.MasterSettlement, SecretRef: "nora/acme", Chains: []string{"solana"},
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := timeAfter(t)
	w, err := f.svc.CreateWallet(bg, domain.NewWallet{MasterID: m.ID, Kind: domain.WalletTemporary, Purpose: domain.WalletSettlement, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := f.hd.Derive(0, domain.SVM)
	if w.Address != string(want.Address) || w.OwnerRef != "" || w.Kind != domain.WalletTemporary {
		t.Errorf("wallet = %+v, want address %s", w, want.Address)
	}
	if fmt.Sprint(f.watched(t, 800_000_001)) != fmt.Sprint([]string{w.Address}) {
		t.Errorf("solana watch list = %v (Solana addresses are case-sensitive)", f.watched(t, 800_000_001))
	}
}

func timeAfter(t *testing.T) time.Time { t.Helper(); return time.Now().Add(time.Hour) }
