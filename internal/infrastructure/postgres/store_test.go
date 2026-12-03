package postgres_test

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
	"github.com/LoopRail/nora/internal/ports"
)

type fixture struct {
	pool      *pgxpool.Pool
	wallets   *postgres.WalletStore
	transfers *postgres.TransferStore
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := migrated(t)
	return fixture{pool: pool, wallets: postgres.NewWalletStore(pool), transfers: postgres.NewTransferStore(pool)}
}

// evmMaster creates an EVM custody master active on the given chains.
func (f fixture) evmMaster(t *testing.T, name, project string, chains ...int64) domain.MasterWallet {
	t.Helper()
	m, err := f.wallets.CreateMaster(ctx, domain.NewMasterWallet{
		Name: name, ProjectRef: project, Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "vault://" + name,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chains {
		if err := f.wallets.EnableChain(ctx, m.ID, c); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

// counting derives evm addresses from an index, offset so two masters never collide.
func counting(base int) ports.AddressDeriver {
	return func(i uint32) (string, error) { return evmAddr(base + int(i)), nil }
}

func (f fixture) wallet(t *testing.T, master, owner string, derive ports.AddressDeriver) domain.Wallet {
	t.Helper()
	w, err := f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: master, OwnerRef: owner}, derive)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func wantIs(t *testing.T, err, target error, what string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%s: error = %v, want %v", what, err, target)
	}
}

// --- masters --------------------------------------------------------------------------------

func TestCreateMaster_UsesTheCurrentSchemeAndValidates(t *testing.T) {
	f := newFixture(t)
	m, err := f.wallets.CreateMaster(ctx, domain.NewMasterWallet{Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "vault://acme"})
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemeID != "v1-evm" || m.Status != domain.MasterActive || m.ID == "" || m.Network != domain.EVM || len(m.Chains) != 0 {
		t.Errorf("master = %+v", m)
	}
	svm, err := f.wallets.CreateMaster(ctx, domain.NewMasterWallet{Name: "acme-svm", ProjectRef: "acme", Network: domain.SVM, Purpose: domain.MasterCustody, SecretRef: "vault://acme-svm"})
	if err != nil || svm.SchemeID != "v1-svm" {
		t.Errorf("svm master = %+v, %v", svm, err)
	}

	valid := domain.NewMasterWallet{Name: "n", ProjectRef: "p", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "s"}
	bad := map[string]func(*domain.NewMasterWallet){
		"no name":                   func(n *domain.NewMasterWallet) { n.Name = " " },
		"no project":                func(n *domain.NewMasterWallet) { n.ProjectRef = "" },
		"no secret":                 func(n *domain.NewMasterWallet) { n.SecretRef = "" },
		"unknown purpose":           func(n *domain.NewMasterWallet) { n.Purpose = "hot" },
		"unknown network":           func(n *domain.NewMasterWallet) { n.Network = "bitcoin" },
		"stellar (no HD)":           func(n *domain.NewMasterWallet) { n.Network = domain.Stellar },
		"unknown scheme":            func(n *domain.NewMasterWallet) { n.SchemeID = "v99" },
		"scheme of another network": func(n *domain.NewMasterWallet) { n.SchemeID = "v1-svm" },
	}
	for name, mutate := range bad {
		n := valid
		mutate(&n)
		_, err := f.wallets.CreateMaster(ctx, n)
		wantIs(t, err, domain.ErrInvalid, name)
	}
}

func TestCreateMaster_RefusesDuplicates(t *testing.T) {
	f := newFixture(t)
	base := domain.NewMasterWallet{Name: "a", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "vault://a"}
	if _, err := f.wallets.CreateMaster(ctx, base); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*domain.NewMasterWallet){
		"same project, network and purpose":       func(n *domain.NewMasterWallet) { n.Name, n.SecretRef = "b", "vault://b" },
		"same name":                               func(n *domain.NewMasterWallet) { n.ProjectRef, n.SecretRef = "other", "vault://c" },
		"same secret (would share every address)": func(n *domain.NewMasterWallet) { n.Name, n.ProjectRef = "d", "other" },
	} {
		n := base
		mutate(&n)
		_, err := f.wallets.CreateMaster(ctx, n)
		wantIs(t, err, domain.ErrAlreadyExists, name)
	}

	// Retiring frees the slot: that is how a key is rotated.
	m, _ := f.wallets.GetMaster(ctx, mustMasterID(t, f, "a"))
	if err := f.wallets.RetireMaster(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	n := base
	n.Name, n.SecretRef = "a2", "vault://a2"
	if _, err := f.wallets.CreateMaster(ctx, n); err != nil {
		t.Errorf("a replacement after retiring: %v", err)
	}
}

func mustMasterID(t *testing.T, f fixture, name string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(ctx, `SELECT id FROM master_wallets WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMasterChains_EnableIsIdempotentAndDisableKeepsTheRow(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme")

	for i := 0; i < 3; i++ {
		if err := f.wallets.EnableChain(ctx, m.ID, 8453); err != nil {
			t.Fatalf("enable #%d: %v", i, err)
		}
	}
	f.wallets.EnableChain(ctx, m.ID, 42220)
	got, _ := f.wallets.GetMaster(ctx, m.ID)
	if fmt.Sprint(got.Chains) != "[8453 42220]" {
		t.Errorf("chains = %v", got.Chains)
	}

	if err := f.wallets.DisableChain(ctx, m.ID, 42220); err != nil {
		t.Fatal(err)
	}
	got, _ = f.wallets.GetMaster(ctx, m.ID)
	if fmt.Sprint(got.Chains) != "[8453]" {
		t.Errorf("after disabling, chains = %v", got.Chains)
	}
	// Enabling again brings it back.
	f.wallets.EnableChain(ctx, m.ID, 42220)
	got, _ = f.wallets.GetMaster(ctx, m.ID)
	if fmt.Sprint(got.Chains) != "[8453 42220]" {
		t.Errorf("after re-enabling, chains = %v", got.Chains)
	}

	wantIs(t, f.wallets.DisableChain(ctx, m.ID, 1), domain.ErrNotFound, "disabling a chain that was never enabled")
	wantIs(t, f.wallets.EnableChain(ctx, m.ID, 0), domain.ErrInvalid, "chain id 0")
	wantIs(t, f.wallets.EnableChain(ctx, "00000000-0000-0000-0000-000000000000", 1), domain.ErrNotFound, "an unknown master")
	wantIs(t, f.wallets.EnableChain(ctx, "not-a-uuid", 1), domain.ErrNotFound, "a malformed master id")

	f.wallets.RetireMaster(ctx, m.ID)
	wantIs(t, f.wallets.EnableChain(ctx, m.ID, 10), domain.ErrMasterRetired, "enabling a chain on a retired master")
	wantIs(t, f.wallets.RetireMaster(ctx, "00000000-0000-0000-0000-000000000000"), domain.ErrNotFound, "retiring an unknown master")
	if err := f.wallets.RetireMaster(ctx, m.ID); err != nil {
		t.Errorf("retiring twice must be fine: %v", err)
	}
}

func TestGetMaster_NotFound(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope", ""} {
		_, err := f.wallets.GetMaster(ctx, id)
		wantIs(t, err, domain.ErrNotFound, "id "+id)
	}
}

// --- wallets --------------------------------------------------------------------------------

func TestCreateWallet_AllocatesSequentialIndexesAndStoresTheAddress(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)
	for want := uint32(0); want < 4; want++ {
		w := f.wallet(t, m.ID, "user-1", counting(100))
		if w.DerivationIndex != want || w.Address != evmAddr(100+int(want)) || w.MasterID != m.ID || w.Network != domain.EVM ||
			w.Kind != domain.WalletPermanent || w.Purpose != domain.WalletDeposit || w.Status != domain.WalletActive || w.OwnerRef != "user-1" {
			t.Fatalf("wallet %d = %+v", want, w)
		}
	}
	// A person can have many wallets.
	ws, err := f.wallets.ListWallets(ctx, "user-1")
	if err != nil || len(ws) != 4 {
		t.Errorf("list = %d, %v", len(ws), err)
	}
	for i := 1; i < len(ws); i++ {
		if ws[i].DerivationIndex < ws[i-1].DerivationIndex {
			t.Error("wallets must come back oldest first")
		}
	}
}

func TestCreateWallet_AFailedDeriveHandsTheIndexBack(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)
	f.wallet(t, m.ID, "u", counting(100)) // index 0

	boom := errors.New("vault is down")
	_, err := f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, func(uint32) (string, error) { return "", boom })
	wantIs(t, err, boom, "a deriver failure")

	notAnAddress := func(uint32) (string, error) { return "garbage", nil }
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, notAnAddress)
	if err == nil {
		t.Error("a derived address that is not an address must be refused")
	}

	// The same address as an existing wallet (a broken deriver) is refused too.
	dup := func(uint32) (string, error) { return evmAddr(100), nil }
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, dup)
	wantIs(t, err, domain.ErrAlreadyExists, "a deriver returning an address already in use")

	// Nothing above used up an index beyond the wallet that did succeed.
	var next int64
	f.pool.QueryRow(ctx, `SELECT next_index FROM master_wallets WHERE id = $1`, m.ID).Scan(&next)
	var count int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM wallets WHERE master_id = $1`, m.ID).Scan(&count)
	if int(next) != count {
		t.Errorf("next index %d but %d wallets: a failed creation left a gap", next, count)
	}
}

func TestCreateWallet_ConcurrentCreatorsGetUniqueGaplessIndexes(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)
	const n = 30
	var wg sync.WaitGroup
	out := make(chan uint32, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w, err := f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: fmt.Sprintf("user-%d", i)}, counting(1000))
			if err != nil {
				t.Error(err)
				return
			}
			out <- w.DerivationIndex
		}(i)
	}
	wg.Wait()
	close(out)
	var got []int
	for v := range out {
		got = append(got, int(v))
	}
	sort.Ints(got)
	for i, v := range got {
		if v != i {
			t.Fatalf("indexes are not 0..%d without gaps or repeats: %v", n-1, got)
		}
	}
}

func TestCreateWallet_Canonicalises_Validates_AndHandlesUnusableMasters(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)

	checksummed := func(uint32) (string, error) { return common.HexToAddress(evmAddr(0xabcdef)).Hex(), nil }
	w := f.wallet(t, m.ID, "u", checksummed)
	if w.Address != evmAddr(0xabcdef) {
		t.Errorf("an EVM address must be stored lower-case, got %s", w.Address)
	}
	found, err := f.wallets.FindWalletByAddress(ctx, domain.EVM, common.HexToAddress(evmAddr(0xabcdef)).Hex())
	if err != nil || found.ID != w.ID {
		t.Errorf("lookup by the checksummed form: %v", err)
	}

	soon := time.Now().Add(time.Hour)
	past := time.Now().Add(-time.Hour)
	derive := counting(2000)
	for name, n := range map[string]domain.NewWallet{
		"a deposit wallet nobody owns": {MasterID: m.ID},
		"temporary with no expiry":     {MasterID: m.ID, OwnerRef: "u", Kind: domain.WalletTemporary},
		"temporary already expired":    {MasterID: m.ID, OwnerRef: "u", Kind: domain.WalletTemporary, ExpiresAt: &past},
		"permanent that expires":       {MasterID: m.ID, OwnerRef: "u", ExpiresAt: &soon},
		"a permanent sweep wallet":     {MasterID: m.ID, Purpose: domain.WalletSweep},
		"unknown kind":                 {MasterID: m.ID, OwnerRef: "u", Kind: "ephemeral"},
		"unknown purpose":              {MasterID: m.ID, OwnerRef: "u", Purpose: "airdrop"},
		"no master":                    {OwnerRef: "u"},
	} {
		_, err := f.wallets.CreateWallet(ctx, n, derive)
		wantIs(t, err, domain.ErrInvalid, name)
	}
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, nil)
	wantIs(t, err, domain.ErrInvalid, "no deriver")

	// Settlement and sweep wallets are temporary and belong to no user.
	for _, p := range []domain.WalletPurpose{domain.WalletSettlement, domain.WalletSweep} {
		w, err := f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, Kind: domain.WalletTemporary, Purpose: p, ExpiresAt: &soon, Label: "batch 7"}, derive)
		if err != nil || w.OwnerRef != "" || w.ExpiresAt == nil || w.Label != "batch 7" || w.Kind != domain.WalletTemporary {
			t.Errorf("%s wallet = %+v, %v", p, w, err)
		}
	}

	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: "00000000-0000-0000-0000-000000000000", OwnerRef: "u"}, derive)
	wantIs(t, err, domain.ErrNotFound, "an unknown master")
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: "junk", OwnerRef: "u"}, derive)
	wantIs(t, err, domain.ErrNotFound, "a malformed master id")

	f.pool.Exec(ctx, `UPDATE master_wallets SET next_index = 2147483648 WHERE id = $1`, m.ID)
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, derive)
	wantIs(t, err, domain.ErrNoIndexAvailable, "an exhausted master")

	f.wallets.RetireMaster(ctx, m.ID)
	_, err = f.wallets.CreateWallet(ctx, domain.NewWallet{MasterID: m.ID, OwnerRef: "u"}, derive)
	wantIs(t, err, domain.ErrMasterRetired, "a retired master")
}

func TestCreateWallet_WithTheRealHDDerivation(t *testing.T) {
	f := newFixture(t)
	hd, err := wallet.NewHD("test test test test test test test test test test test junk")
	if err != nil {
		t.Fatal(err)
	}
	deriveFor := func(network domain.NetworkType) ports.AddressDeriver {
		return func(i uint32) (string, error) {
			d, err := hd.Derive(i, network)
			if err != nil {
				return "", err
			}
			return string(d.Address), nil
		}
	}

	evm := f.evmMaster(t, "acme", "acme", 8453, 42220)
	svm, err := f.wallets.CreateMaster(ctx, domain.NewMasterWallet{Name: "acme-svm", ProjectRef: "acme", Network: domain.SVM, Purpose: domain.MasterCustody, SecretRef: "vault://svm"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		w := f.wallet(t, evm.ID, "u", deriveFor(domain.EVM))
		want, _ := hd.Derive(w.DerivationIndex, domain.EVM)
		if w.Address != domain.CanonicalAddress(domain.EVM, string(want.Address)) {
			t.Errorf("EVM index %d: stored %s, derived %s", w.DerivationIndex, w.Address, want.Address)
		}
		sw := f.wallet(t, svm.ID, "u", deriveFor(domain.SVM))
		swant, _ := hd.Derive(sw.DerivationIndex, domain.SVM)
		if sw.Address != string(swant.Address) {
			t.Errorf("SVM index %d: stored %s, derived %s (Solana addresses are case-sensitive)", sw.DerivationIndex, sw.Address, swant.Address)
		}
	}
}

func TestWallets_FindRetireAndWatchList(t *testing.T) {
	f := newFixture(t)
	acme := f.evmMaster(t, "acme", "acme", 8453, 42220)
	globex := f.evmMaster(t, "globex", "globex", 8453)
	a1 := f.wallet(t, acme.ID, "u1", counting(100))
	a2 := f.wallet(t, acme.ID, "u2", counting(100))
	g1 := f.wallet(t, globex.ID, "u3", counting(5000))

	watch := func(chain int64) string {
		got, err := f.wallets.WatchAddresses(ctx, chain)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(got)
	}
	if got := watch(8453); got != fmt.Sprint([]string{a1.Address, a2.Address, g1.Address}) {
		t.Errorf("chain 8453 watch list = %s", got)
	}
	if got := watch(42220); got != fmt.Sprint([]string{a1.Address, a2.Address}) {
		t.Errorf("chain 42220 watch list = %s (globex is not active there)", got)
	}
	if got := watch(1); got != "[]" {
		t.Errorf("a chain nobody enabled watches nothing: %s", got)
	}

	f.wallets.RetireWallet(ctx, a2.ID)
	f.wallets.DisableChain(ctx, acme.ID, 42220)
	if got := watch(8453); got != fmt.Sprint([]string{a1.Address, g1.Address}) {
		t.Errorf("a retired wallet must not be watched: %s", got)
	}
	if got := watch(42220); got != "[]" {
		t.Errorf("a disabled chain must not be watched: %s", got)
	}

	if err := f.wallets.RetireWallet(ctx, a2.ID); err != nil {
		t.Errorf("retiring twice: %v", err)
	}
	got, _ := f.wallets.GetWallet(ctx, a2.ID)
	if got.Status != domain.WalletRetired || got.RetiredAt == nil {
		t.Errorf("retired wallet = %+v", got)
	}
	wantIs(t, f.wallets.RetireWallet(ctx, "00000000-0000-0000-0000-000000000000"), domain.ErrNotFound, "retiring an unknown wallet")
	_, err := f.wallets.GetWallet(ctx, "junk")
	wantIs(t, err, domain.ErrNotFound, "a malformed wallet id")
	_, err = f.wallets.FindWalletByAddress(ctx, domain.EVM, evmAddr(77777))
	wantIs(t, err, domain.ErrNotFound, "an unknown address")
	if ws, _ := f.wallets.ListWallets(ctx, "nobody"); len(ws) != 0 {
		t.Error("an unknown owner has no wallets")
	}
}

func TestMasterAddresses_ActiveWalletsOfOneMasterInIndexOrder(t *testing.T) {
	f := newFixture(t)
	a := f.evmMaster(t, "acme", "acme", 8453)
	b := f.evmMaster(t, "globex", "globex", 8453)
	a0 := f.wallet(t, a.ID, "u", counting(100))
	a1 := f.wallet(t, a.ID, "u", counting(100))
	f.wallet(t, b.ID, "u", counting(5000))
	f.wallets.RetireWallet(ctx, a0.ID)

	got, err := f.wallets.MasterAddresses(ctx, a.ID)
	if err != nil || fmt.Sprint(got) != fmt.Sprint([]string{a1.Address}) {
		t.Errorf("got %v, %v; want only the active wallet of this master", got, err)
	}
	if none, err := f.wallets.MasterAddresses(ctx, "junk"); err != nil || len(none) != 0 {
		t.Errorf("an unknown master has no addresses: %v, %v", none, err)
	}
}
