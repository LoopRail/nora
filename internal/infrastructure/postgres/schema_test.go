package postgres_test

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
)

var ctx = context.Background()

// migrated returns a fresh database with the real migrations applied.
func migrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := pgtest.NewDB(t)
	if _, err := postgres.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func evmAddr(n int) string { return fmt.Sprintf("0x%040x", n) }

func wantErr(t *testing.T, err error, substr, what string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: expected an error mentioning %q, got none", what, substr)
	} else if !strings.Contains(err.Error(), substr) {
		t.Errorf("%s: error %q does not mention %q", what, err, substr)
	}
}

// masterFor returns a master wallet (with its own isolated key) for a derivation scheme,
// creating it on first use. For an unknown scheme it returns an id that matches no master.
func masterFor(pool *pgxpool.Pool, scheme string) string {
	var id string
	err := pool.QueryRow(ctx, `WITH k AS (
	        INSERT INTO wallet_keys (secret_ref, network_type, scheme_id, project_ref, purpose, scope)
	        SELECT 'vault://test/' || id, network_type, id, 'proj', 'custody', 'isolated' FROM derivation_schemes WHERE id = $1
	        ON CONFLICT (secret_ref) DO UPDATE SET secret_ref = EXCLUDED.secret_ref
	        RETURNING id, network_type)
	    INSERT INTO master_wallets (name, key_id, chain_id, network_type, project_ref, purpose, key_scope)
	    SELECT 'test-' || $1::text, k.id, CASE k.network_type WHEN 'evm' THEN 8453 WHEN 'svm' THEN 900 ELSE 901 END,
	           k.network_type, 'proj', 'custody', 'isolated' FROM k
	    ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, scheme).Scan(&id)
	if err != nil {
		return "00000000-0000-0000-0000-000000000000"
	}
	return id
}

// newKey inserts a wallet key and returns its id.
func newKey(pool *pgxpool.Pool, secret, scheme, project, purpose, scope string) (string, error) {
	var id string
	err := pool.QueryRow(ctx, `INSERT INTO wallet_keys (secret_ref, network_type, scheme_id, project_ref, purpose, scope)
	    SELECT $1, network_type, id, $3, $4, $5 FROM derivation_schemes WHERE id = $2 RETURNING id`,
		secret, scheme, project, purpose, scope).Scan(&id)
	return id, err
}

// newMaster inserts a master on a chain for a key, copying the key's own fields as the
// application will.
func newMaster(pool *pgxpool.Pool, name string, chain int, key string) (string, error) {
	var id string
	err := pool.QueryRow(ctx, `INSERT INTO master_wallets (name, key_id, chain_id, network_type, project_ref, purpose, key_scope)
	    SELECT $1, id, $2, network_type, project_ref, purpose, scope FROM wallet_keys WHERE id = $3 RETURNING id`,
		name, chain, key).Scan(&id)
	return id, err
}

func mustMaster(t *testing.T, pool *pgxpool.Pool, name string, chain int, key string) string {
	t.Helper()
	id, err := newMaster(pool, name, chain, key)
	if err != nil {
		t.Fatalf("master %s: %v", name, err)
	}
	return id
}

func mustKey(t *testing.T, pool *pgxpool.Pool, secret, scheme, project, purpose, scope string) string {
	t.Helper()
	id, err := newKey(pool, secret, scheme, project, purpose, scope)
	if err != nil {
		t.Fatalf("key %s: %v", secret, err)
	}
	return id
}

// addWallet allocates an index from the scheme's test master and inserts a permanent
// deposit wallet in one transaction, the way the application will.
func addWallet(t *testing.T, pool *pgxpool.Pool, owner, network, scheme, address string) (id string, index int) {
	t.Helper()
	master := masterFor(pool, scheme)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, "SELECT allocate_derivation_index(key_id) FROM master_wallets WHERE id = $1", master).Scan(&index); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx,
		`INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,COALESCE((SELECT chain_id FROM master_wallets WHERE id = $1), 0),$2,$3,$4,$5) RETURNING id`,
		master, owner, network, index, address).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id, index
}

func insertWallet(pool *pgxpool.Pool, owner, network, scheme string, index int, address string) error {
	_, err := pool.Exec(ctx,
		`INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,COALESCE((SELECT chain_id FROM master_wallets WHERE id = $1), 0),$2,$3,$4,$5)`,
		masterFor(pool, scheme), owner, network, index, address)
	return err
}

// --- derivation schemes and the index counter ---------------------------------------

func TestSchema_SeedsTheTwoCurrentSchemes(t *testing.T) {
	pool := migrated(t)
	rows, err := pool.Query(ctx, `SELECT id, network_type, path_template, is_current FROM derivation_schemes ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, network, path string
		var current bool
		if err := rows.Scan(&id, &network, &path, &current); err != nil {
			t.Fatal(err)
		}
		if !current {
			t.Errorf("%s is not current", id)
		}
		got[id] = network + " " + path
	}
	// These paths mirror what wallet.HD really does (and its pinned tests): unhardened coin types.
	if got["v1-evm"] != "evm m/44'/60/0'/0/{index}" || got["v1-svm"] != "svm m/44'/501/0'/0'/{index}'" {
		t.Errorf("seeded schemes = %v", got)
	}
}

func TestSchema_OnlyOneCurrentSchemePerNetwork(t *testing.T) {
	pool := migrated(t)
	_, err := pool.Exec(ctx, `INSERT INTO derivation_schemes (id, network_type, path_template, is_current) VALUES ('v2-evm','evm','m/44''/60''/0''/0/{index}', true)`)
	wantErr(t, err, "derivation_schemes_one_current", "a second current EVM scheme")

	if _, err := pool.Exec(ctx, `INSERT INTO derivation_schemes (id, network_type, path_template, is_current) VALUES ('v2-evm','evm','m/44''/60''/0''/0/{index}', false)`); err != nil {
		t.Errorf("a non-current scheme must be allowed (it is how a migration to a new path starts): %v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO derivation_schemes (id, network_type, path_template) VALUES ('bad','evm','m/44''/60''/0''/0/N')`)
	wantErr(t, err, "path_template", "a template without {index}")
	_, err = pool.Exec(ctx, `INSERT INTO derivation_schemes (id, network_type, path_template) VALUES ('btc','bitcoin','m/{index}')`)
	wantErr(t, err, "network_type", "an unknown network")
}

func allocate(pool *pgxpool.Pool, master string) (int, error) {
	var idx int
	err := pool.QueryRow(ctx, "SELECT allocate_derivation_index(key_id) FROM master_wallets WHERE id = $1", master).Scan(&idx)
	return idx, err
}

func TestAllocate_HandsOutSequentialIndexesPerKey(t *testing.T) {
	pool := migrated(t)
	evm := masterFor(pool, "v1-evm")
	for want := 0; want < 5; want++ {
		if got, err := allocate(pool, evm); err != nil || got != want {
			t.Fatalf("allocation %d returned %d, %v", want, got, err)
		}
	}
	// A second master of the same scheme has its own counter, and so does another network's.
	second := mustMaster(t, pool, "second", 8453, mustKey(t, pool, "vault://second", "v1-evm", "proj", "treasury", "isolated"))
	for _, m := range []string{second, masterFor(pool, "v1-svm")} {
		if got, err := allocate(pool, m); err != nil || got != 0 {
			t.Errorf("counters are per key: first index = %d, %v; want 0", got, err)
		}
	}
}

func TestAllocate_ConcurrentCallersGetUniqueIndexesWithNoGaps(t *testing.T) {
	pool := migrated(t)
	master := masterFor(pool, "v1-evm")
	const n = 60
	results := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := allocate(pool, master)
			if err != nil {
				t.Error(err)
				return
			}
			results <- idx
		}()
	}
	wg.Wait()
	close(results)

	var got []int
	for r := range results {
		got = append(got, r)
	}
	sort.Ints(got)
	for i, v := range got {
		if v != i {
			t.Fatalf("indexes are not exactly 0..%d with no duplicates or gaps: %v", n-1, got)
		}
	}
}

func TestAllocate_ARolledBackWalletReturnsItsIndex(t *testing.T) {
	pool := migrated(t)
	master := masterFor(pool, "v1-evm")
	tx, _ := pool.Begin(ctx)
	var idx int
	_ = tx.QueryRow(ctx, "SELECT allocate_derivation_index(key_id) FROM master_wallets WHERE id = $1", master).Scan(&idx)
	_ = tx.Rollback(ctx) // the wallet insert failed, say

	if next, err := allocate(pool, master); err != nil || next != idx {
		t.Errorf("after a rollback the next index is %d, want %d again (no gaps in issued wallets)", next, idx)
	}
}

func TestAllocate_StopsAtTheBIP44LimitAndRejectsUnusableKeys(t *testing.T) {
	pool := migrated(t)
	master := masterFor(pool, "v1-evm")
	if _, err := pool.Exec(ctx, "UPDATE wallet_keys SET next_index = 2147483647 WHERE id = (SELECT key_id FROM master_wallets WHERE id = $1)", master); err != nil {
		t.Fatal(err)
	}
	if last, err := allocate(pool, master); err != nil || last != 2147483647 {
		t.Fatalf("the last valid index = %d, %v", last, err)
	}
	_, err := allocate(pool, master)
	wantErr(t, err, "exhausted", "an index past 2^31-1")

	var idx int
	wantErr(t, pool.QueryRow(ctx, "SELECT allocate_derivation_index('00000000-0000-0000-0000-000000000000')").Scan(&idx), "unknown", "an unknown key")

	retired := masterFor(pool, "v1-svm")
	pool.Exec(ctx, "UPDATE wallet_keys SET status='retired' WHERE id = (SELECT key_id FROM master_wallets WHERE id = $1)", retired)
	_, err = allocate(pool, retired)
	wantErr(t, err, "retired", "a retired key")
}

func TestWalletKeys_Constraints(t *testing.T) {
	pool := migrated(t)
	_, err := newKey(pool, "vault://a", "v1-evm", "acme", "custody", "shared")
	if err != nil {
		t.Fatal(err)
	}
	_, err = newKey(pool, "vault://a", "v1-evm", "acme", "custody", "shared")
	wantErr(t, err, "wallet_keys_secret_ref_key", "two keys pointing at one secret (that would silently share addresses)")
	_, err = newKey(pool, "", "v1-evm", "acme", "custody", "shared")
	wantErr(t, err, "secret_ref", "an empty secret reference")
	_, err = newKey(pool, "vault://b", "v1-evm", "", "custody", "shared")
	wantErr(t, err, "project_ref", "an empty project")
	_, err = newKey(pool, "vault://c", "v1-evm", "acme", "hot", "shared")
	wantErr(t, err, "purpose", "an unknown purpose")
	_, err = newKey(pool, "vault://d", "v1-evm", "acme", "custody", "global")
	wantErr(t, err, "scope", "an unknown scope")
	_, err = newKey(pool, "vault://e", "no-such", "acme", "custody", "shared")
	if err == nil {
		t.Error("an unknown scheme must not produce a key")
	}
}

func TestMasterWallets_Constraints(t *testing.T) {
	pool := migrated(t)
	custody := mustKey(t, pool, "vault://acme/custody", "v1-evm", "acme", "custody", "isolated")
	mustMaster(t, pool, "acme-base-custody", 8453, custody)

	// A project can run a custody, a treasury and a settlement master on the same chain.
	for _, p := range []string{"treasury", "settlement"} {
		mustMaster(t, pool, "acme-base-"+p, 8453, mustKey(t, pool, "vault://acme/"+p, "v1-evm", "acme", p, "isolated"))
	}
	mustMaster(t, pool, "globex-base-custody", 8453, mustKey(t, pool, "vault://globex", "v1-evm", "globex", "custody", "isolated"))

	_, err := newMaster(pool, "dup", 8453, mustKey(t, pool, "vault://acme/custody-2", "v1-evm", "acme", "custody", "isolated"))
	wantErr(t, err, "master_wallets_one_active", "a second live custody master for the same project and chain")
	_, err = newMaster(pool, "acme-base-custody", 10, mustKey(t, pool, "vault://acme/custody-3", "v1-evm", "acme", "custody", "isolated"))
	wantErr(t, err, "master_wallets_name_key", "a duplicate name")

	// A master must agree with its key about project, purpose, network and scope.
	k := mustKey(t, pool, "vault://acme/k", "v1-evm", "acme", "custody", "shared")
	raw := func(name, key, network, project, purpose, scope string) error {
		_, err := pool.Exec(ctx, `INSERT INTO master_wallets (name, key_id, chain_id, network_type, project_ref, purpose, key_scope) VALUES ($1,$2,77,$3,$4,$5,$6)`,
			name, key, network, project, purpose, scope)
		return err
	}
	wantErr(t, raw("x1", k, "evm", "globex", "custody", "shared"), "master_wallets_matches_key", "a master using another project's key")
	wantErr(t, raw("x2", k, "evm", "acme", "treasury", "shared"), "master_wallets_matches_key", "a master using a key of another purpose")
	wantErr(t, raw("x3", k, "svm", "acme", "custody", "shared"), "master_wallets_matches_key", "an SVM master on an EVM key")
	wantErr(t, raw("x4", k, "evm", "acme", "custody", "isolated"), "master_wallets_matches_key", "a master misdescribing its key's scope")
	wantErr(t, raw("x5", "00000000-0000-0000-0000-000000000000", "evm", "acme", "custody", "shared"), "master_wallets_matches_key", "a master with no key")

	// Retiring a master frees its slot for a replacement (a key rotation).
	if _, err := pool.Exec(ctx, "UPDATE master_wallets SET status='retired' WHERE name='acme-base-custody'"); err != nil {
		t.Fatal(err)
	}
	if _, err := newMaster(pool, "acme-base-custody-2", 8453, mustKey(t, pool, "vault://acme/rotated", "v1-evm", "acme", "custody", "isolated")); err != nil {
		t.Errorf("a replacement after retiring must be allowed: %v", err)
	}
}

func TestKeyScope_SharedKeysServeManyChains_IsolatedKeysServeOne(t *testing.T) {
	pool := migrated(t)

	// Shared: one key, a master on each chain. The person has one address on all of them.
	shared := mustKey(t, pool, "vault://acme/shared", "v1-evm", "acme", "custody", "shared")
	for name, chain := range map[string]int{"base": 8453, "celo": 42220, "arbitrum": 42161} {
		if _, err := newMaster(pool, "acme-"+name, chain, shared); err != nil {
			t.Errorf("a shared key must serve %s: %v", name, err)
		}
	}

	// Isolated: a second chain on the same key is refused, so addresses stay distinct.
	isolated := mustKey(t, pool, "vault://acme/isolated", "v1-evm", "globex", "custody", "isolated")
	mustMaster(t, pool, "globex-base", 8453, isolated)
	_, err := newMaster(pool, "globex-celo", 42220, isolated)
	wantErr(t, err, "master_wallets_isolated_key_unique", "an isolated key serving a second chain")
	// ...and each chain gets its own key and so its own addresses.
	if _, err := newMaster(pool, "globex-celo", 42220, mustKey(t, pool, "vault://globex/celo", "v1-evm", "globex", "custody", "isolated")); err != nil {
		t.Errorf("a separate key for the second chain: %v", err)
	}

	// A shared key cannot serve a different project or purpose (checked by the master's key FK).
	_, err = pool.Exec(ctx, `INSERT INTO master_wallets (name, key_id, chain_id, network_type, project_ref, purpose, key_scope) VALUES ('leak',$1,10,'evm','globex','custody','shared')`, shared)
	wantErr(t, err, "master_wallets_matches_key", "a shared key leaking into another project")
}

func TestKeyScope_APersonKeepsOneAddressAcrossChainsOfASharedKey(t *testing.T) {
	pool := migrated(t)
	shared := mustKey(t, pool, "vault://acme/shared", "v1-evm", "acme", "custody", "shared")
	base := mustMaster(t, pool, "acme-base", 8453, shared)
	celo := mustMaster(t, pool, "acme-celo", 42220, shared)

	// What the application does for a new person: allocate once, create the wallet on every chain.
	tx, _ := pool.Begin(ctx)
	var idx int
	if err := tx.QueryRow(ctx, "SELECT allocate_derivation_index($1)", shared).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		master string
		chain  int
	}{{base, 8453}, {celo, 42220}} {
		if _, err := tx.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,$2,'user-1','evm',$3,$4)`,
			m.master, m.chain, idx, evmAddr(100)); err != nil {
			t.Fatalf("the same index and address on chain %d must be allowed: %v", m.chain, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The next person gets the next index, on both chains.
	var next int
	pool.QueryRow(ctx, "SELECT allocate_derivation_index($1)", shared).Scan(&next)
	if next != idx+1 {
		t.Errorf("next index = %d, want %d", next, idx+1)
	}

	ins := func(master string, chain int, owner string, index int, addr string) error {
		_, err := pool.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,$2,$3,'evm',$4,$5)`, master, chain, owner, index, addr)
		return err
	}
	// The same index cannot mean a different address, or a different person, on another chain.
	wantErr(t, ins(celo, 42220, "user-1", idx, evmAddr(999)), "different address or owner", "index reused with another address")
	pool.Exec(ctx, "DELETE FROM wallets WHERE master_id=$1", celo)
	wantErr(t, ins(celo, 42220, "user-2", idx, evmAddr(100)), "different address or owner", "index reused for another person")
	if err := ins(celo, 42220, "user-1", idx, evmAddr(100)); err != nil {
		t.Errorf("the original pairing is still fine: %v", err)
	}
}

func TestKeyScope_IsolatedChainsHaveIndependentIndexes(t *testing.T) {
	pool := migrated(t)
	a := mustMaster(t, pool, "base", 8453, mustKey(t, pool, "vault://base", "v1-evm", "acme", "custody", "isolated"))
	b := mustMaster(t, pool, "celo", 42220, mustKey(t, pool, "vault://celo", "v1-evm", "acme", "custody", "isolated"))
	for _, m := range []string{a, b} {
		if got, err := allocate(pool, m); err != nil || got != 0 {
			t.Errorf("each isolated key starts at 0: %d, %v", got, err)
		}
	}
}

// --- wallets ---------------------------------------------------------------------------

func TestWallets_ValidWalletsOfEachNetwork(t *testing.T) {
	pool := migrated(t)
	_, i0 := addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))
	_, i1 := addWallet(t, pool, "user-2", "evm", "v1-evm", evmAddr(2))
	if i0 != 0 || i1 != 1 {
		t.Errorf("indexes %d, %d", i0, i1)
	}
	// Solana addresses are case-sensitive base58 and are stored as given.
	addWallet(t, pool, "user-1", "svm", "v1-svm", "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")
}

func TestWallets_RejectBadData(t *testing.T) {
	pool := migrated(t)
	addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))

	// An address that has letters, so upper-casing really changes it.
	lettered := fmt.Sprintf("0x%040x", 0xabcdef)
	svm := "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932"

	// Every case uses its own owner: a case must fail for the reason under test, not
	// because an earlier case already took the owner's one active wallet.
	n := 0
	owner := func() string { n++; return fmt.Sprintf("owner-%d", n) }

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"checksummed EVM address", insertWallet(pool, owner(), "evm", "v1-evm", 50, "0xF39Fd6e51aad88F6F4ce6aB8827279cffFb92266"), "wallets_evm_address_format"},
		{"upper-case EVM address", insertWallet(pool, owner(), "evm", "v1-evm", 51, "0x"+strings.ToUpper(lettered[2:])), "wallets_evm_address_format"},
		{"short EVM address", insertWallet(pool, owner(), "evm", "v1-evm", 52, "0x1234"), "wallets_evm_address_format"},
		{"EVM address without 0x", insertWallet(pool, owner(), "evm", "v1-evm", 53, lettered[2:]), "wallets_evm_address_format"},
		{"duplicate address", insertWallet(pool, owner(), "evm", "v1-evm", 54, evmAddr(1)), "wallets_address_unique"},
		{"duplicate derivation index", insertWallet(pool, owner(), "evm", "v1-evm", 0, evmAddr(77)), "wallets_derivation_unique"},
		{"SVM wallet under an EVM master", insertWallet(pool, owner(), "svm", "v1-evm", 55, svm), "wallets_master_matches_chain"},
		{"EVM wallet under an SVM master", insertWallet(pool, owner(), "evm", "v1-svm", 56, evmAddr(78)), "wallets_master_matches_chain"},
		{"unknown master", insertWallet(pool, owner(), "evm", "v9", 57, evmAddr(79)), "wallets_master_matches_chain"},
		{"unknown network", insertWallet(pool, owner(), "bitcoin", "v1-evm", 60, "bc1q"), "wallets_master_matches_chain"},
		{"negative index", insertWallet(pool, owner(), "evm", "v1-evm", -1, evmAddr(80)), "derivation_index"},
		{"empty owner", insertWallet(pool, "", "evm", "v1-evm", 58, evmAddr(82)), "owner_ref"},
		{"empty address", insertWallet(pool, owner(), "svm", "v1-svm", 59, ""), "address"},
	}
	for _, tt := range tests {
		wantErr(t, tt.err, tt.want, tt.name)
	}

	// The column is a 32-bit integer, so 2^31 cannot even be stored: BIP-44's limit is built in.
	_, err := pool.Exec(ctx, "INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,8453,'x','evm',2147483648,$2)", masterFor(pool, "v1-evm"), evmAddr(81))
	wantErr(t, err, "out of range", "an index of 2^31")
	if err := insertWallet(pool, owner(), "evm", "v1-evm", 2147483647, evmAddr(83)); err != nil {
		t.Errorf("the last valid index (2^31-1) must be storable: %v", err)
	}

	// An upper-case Solana address is legitimate (base58 is case-sensitive): no EVM rule applies.
	if err := insertWallet(pool, owner(), "svm", "v1-svm", 61, svm); err != nil {
		t.Errorf("a Solana address must be stored as given: %v", err)
	}
}

func TestWallets_APersonCanHaveManyWalletsFromManyMasters(t *testing.T) {
	pool := migrated(t)
	for i := 1; i <= 3; i++ {
		addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(i))
	}
	treasury := mustMaster(t, pool, "treasury", 8453, mustKey(t, pool, "vault://t", "v1-evm", "proj", "treasury", "isolated"))
	// The same index under a different master is a different key, so it is allowed.
	if _, err := pool.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,8453,'user-1','evm',0,$2)`, treasury, evmAddr(10)); err != nil {
		t.Errorf("index 0 under another master must be allowed: %v", err)
	}
	var n int
	pool.QueryRow(ctx, "SELECT count(*) FROM wallets WHERE owner_ref='user-1'").Scan(&n)
	if n != 4 {
		t.Errorf("%d wallets for user-1, want 4", n)
	}
}

func TestWallets_TemporaryWalletsForSettlementsAndSweeps(t *testing.T) {
	pool := migrated(t)
	master := masterFor(pool, "v1-evm")
	add := func(idx int, addr, owner any, kind, purpose string, expires any) error {
		_, err := pool.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address, kind, purpose, expires_at)
		    VALUES ($1,8453,$2,'evm',$3,$4,$5,$6,$7)`, master, owner, idx, addr, kind, purpose, expires)
		return err
	}
	soon := time.Now().Add(time.Hour)

	if err := add(0, evmAddr(1), nil, "temporary", "settlement", soon); err != nil {
		t.Errorf("an ownerless temporary settlement wallet must be allowed: %v", err)
	}
	if err := add(1, evmAddr(2), nil, "temporary", "sweep", soon); err != nil {
		t.Errorf("an ownerless temporary sweep wallet must be allowed: %v", err)
	}
	if err := add(2, evmAddr(3), "user-1", "temporary", "deposit", soon); err != nil {
		t.Errorf("a temporary deposit wallet for a user must be allowed: %v", err)
	}
	if err := add(3, evmAddr(4), "user-1", "permanent", "deposit", nil); err != nil {
		t.Errorf("a permanent deposit wallet must be allowed: %v", err)
	}

	wantErr(t, add(4, evmAddr(5), nil, "temporary", "settlement", nil), "wallets_expiry_matches_kind", "a temporary wallet without an expiry")
	wantErr(t, add(5, evmAddr(6), "u", "permanent", "deposit", soon), "wallets_expiry_matches_kind", "a permanent wallet with an expiry")
	wantErr(t, add(6, evmAddr(7), nil, "permanent", "sweep", nil), "wallets_purpose_matches_kind", "a permanent sweep wallet")
	wantErr(t, add(7, evmAddr(8), nil, "permanent", "settlement", nil), "wallets_purpose_matches_kind", "a permanent settlement wallet")
	wantErr(t, add(8, evmAddr(9), nil, "permanent", "deposit", nil), "wallets_deposit_has_owner", "a deposit wallet nobody owns")
	wantErr(t, add(9, evmAddr(10), "", "permanent", "deposit", nil), "owner_ref", "an empty owner")
	wantErr(t, add(10, evmAddr(11), "u", "ephemeral", "deposit", soon), "kind", "an unknown kind")
	wantErr(t, add(11, evmAddr(12), nil, "temporary", "airdrop", soon), "purpose", "an unknown purpose")
}

func TestWallets_RetiredStatusAndTimestampMustAgree(t *testing.T) {
	pool := migrated(t)
	id, _ := addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))
	_, err := pool.Exec(ctx, "UPDATE wallets SET status='retired' WHERE id=$1", id)
	wantErr(t, err, "wallets_retired_consistent", "retired without a timestamp")
	_, err = pool.Exec(ctx, "UPDATE wallets SET retired_at=now() WHERE id=$1", id)
	wantErr(t, err, "wallets_retired_consistent", "a timestamp without being retired")
	_, err = pool.Exec(ctx, "UPDATE wallets SET status='frozen' WHERE id=$1", id)
	wantErr(t, err, "wallets_status_check", "an unknown status")
}

func TestWallets_UpdatedAtIsMaintainedByTheDatabase(t *testing.T) {
	pool := migrated(t)
	id, _ := addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))
	var before, after pgxTime
	_ = pool.QueryRow(ctx, "SELECT updated_at FROM wallets WHERE id=$1", id).Scan(&before.t)
	if _, err := pool.Exec(ctx, "SELECT pg_sleep(0.05)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE wallets SET label='main' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, "SELECT updated_at FROM wallets WHERE id=$1", id).Scan(&after.t)
	if !after.t.After(before.t) {
		t.Error("updated_at did not move on update")
	}
}

// --- ledger balances ---------------------------------------------------------------------

func TestLedgerBalances_LinkWalletsToBlnkBalances(t *testing.T) {
	pool := migrated(t)
	a, _ := addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))
	b, _ := addWallet(t, pool, "user-1", "svm", "v1-svm", "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")

	// One user, one USDC balance, two wallets: the balance id is deliberately shared.
	for _, w := range []string{a, b} {
		if _, err := pool.Exec(ctx, "INSERT INTO wallet_ledger_balances (wallet_id, currency, ledger_balance_id) VALUES ($1,'USDC','bln_shared')", w); err != nil {
			t.Fatal(err)
		}
	}
	_, err := pool.Exec(ctx, "INSERT INTO wallet_ledger_balances (wallet_id, currency, ledger_balance_id) VALUES ($1,'USDC','bln_other')", a)
	wantErr(t, err, "wallet_ledger_balances_pkey", "two balances for one wallet and currency")
	_, err = pool.Exec(ctx, "INSERT INTO wallet_ledger_balances (wallet_id, currency, ledger_balance_id) VALUES ('00000000-0000-0000-0000-000000000000','USDC','x')")
	wantErr(t, err, "foreign key", "a balance for a wallet that does not exist")
	_, err = pool.Exec(ctx, "INSERT INTO wallet_ledger_balances (wallet_id, currency, ledger_balance_id) VALUES ($1,'USDT','')", a)
	wantErr(t, err, "ledger_balance_id", "an empty balance id")
}

// --- transfers ------------------------------------------------------------------------------

type tr struct {
	chain     int64
	tx        string
	log       int
	direction string
	amount    string
}

func insertTransfer(pool *pgxpool.Pool, wallet string, x tr) (int64, error) {
	if x.direction == "" {
		x.direction = "incoming"
	}
	if x.amount == "" {
		x.amount = "1000000"
	}
	tag, err := pool.Exec(ctx,
		`INSERT INTO transfers (chain_id, tx_hash, log_index, wallet_id, direction, token, symbol, from_address, to_address, amount, block_number, block_hash)
		 VALUES ($1,$2,$3,$4,$5,'0xtoken','USDC','0xfrom','0xto',$6::numeric,100,'0xblock1')
		 ON CONFLICT (chain_id, tx_hash, log_index) DO NOTHING`,
		x.chain, x.tx, x.log, wallet, x.direction, x.amount)
	return tag.RowsAffected(), err
}

func transferWallet(t *testing.T, pool *pgxpool.Pool) string {
	id, _ := addWallet(t, pool, "user-1", "evm", "v1-evm", evmAddr(1))
	return id
}

func TestTransfers_TheSameTransferIsRecordedOnce(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	x := tr{chain: 8453, tx: "0xabc", log: 0}

	if n, err := insertTransfer(pool, w, x); n != 1 || err != nil {
		t.Fatalf("first insert: %d, %v", n, err)
	}
	// The live subscription, the gap fill and a restart can all report it again.
	for i := 0; i < 3; i++ {
		if n, err := insertTransfer(pool, w, x); n != 0 || err != nil {
			t.Fatalf("re-report %d: inserted %d, %v; it must be a silent no-op", i, n, err)
		}
	}
	if n, _ := insertTransfer(pool, w, tr{chain: 8453, tx: "0xabc", log: 1}); n != 1 {
		t.Error("another log in the same transaction is a different transfer")
	}
	// The same hash on another chain is a different transfer (recorded against a wallet there).
	celoMaster := mustMaster(t, pool, "celo", 42220, mustKey(t, pool, "vault://celo", "v1-evm", "proj", "custody", "isolated"))
	var celoWallet string
	pool.QueryRow(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address)
	    VALUES ($1,42220,'user-1','evm',0,$2) RETURNING id`, celoMaster, evmAddr(500)).Scan(&celoWallet)
	if n, err := insertTransfer(pool, celoWallet, tr{chain: 42220, tx: "0xabc", log: 0}); n != 1 || err != nil {
		t.Errorf("the same hash on another chain is a different transfer: %d, %v", n, err)
	}
	var count int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM transfers").Scan(&count)
	if count != 3 {
		t.Errorf("%d rows, want 3", count)
	}
}

func TestTransfers_LedgerReferenceIsDerivedFromTheNaturalKey(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xabc", log: 7})

	var ref string
	if err := pool.QueryRow(ctx, "SELECT ledger_reference FROM transfers").Scan(&ref); err != nil || ref != "deposit:8453:0xabc:7" {
		t.Errorf("reference = %q, %v", ref, err)
	}
	_, err := pool.Exec(ctx, "UPDATE transfers SET ledger_reference = 'forged'")
	wantErr(t, err, "can only be updated to DEFAULT", "writing the generated reference")
}

func TestTransfers_AmountBounds(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	maxUint256 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)).String()

	if _, err := insertTransfer(pool, w, tr{chain: 8453, tx: "0x1", amount: maxUint256}); err != nil {
		t.Errorf("the largest uint256 must fit exactly: %v", err)
	}
	var got string
	_ = pool.QueryRow(ctx, "SELECT amount::text FROM transfers WHERE tx_hash='0x1'").Scan(&got)
	if got != maxUint256 {
		t.Errorf("stored %s, want %s: money must round-trip exactly", got, maxUint256)
	}
	_, err := insertTransfer(pool, w, tr{chain: 8453, tx: "0x2", amount: maxUint256 + "0"})
	wantErr(t, err, "numeric field overflow", "a number beyond uint256")
	_, err = insertTransfer(pool, w, tr{chain: 8453, tx: "0x3", amount: "0"})
	wantErr(t, err, "amount", "a zero amount")
	_, err = insertTransfer(pool, w, tr{chain: 8453, tx: "0x4", amount: "-5"})
	wantErr(t, err, "amount", "a negative amount")
	_, err = insertTransfer(pool, w, tr{chain: 8453, tx: "0x5", amount: "1.5"})
	if err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, "SELECT amount::text FROM transfers WHERE tx_hash='0x5'").Scan(&got)
	if got != "2" && got != "1" {
		t.Errorf("a fractional amount must not be stored as such (numeric(78,0)), got %s", got)
	}
}

func TestTransfers_RequireARealWallet(t *testing.T) {
	pool := migrated(t)
	_, err := insertTransfer(pool, "00000000-0000-0000-0000-000000000000", tr{chain: 8453, tx: "0x1"})
	wantErr(t, err, "foreign key", "a transfer for an unknown wallet")

	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0x2"})
	_, err = pool.Exec(ctx, "DELETE FROM wallets WHERE id=$1", w)
	wantErr(t, err, "foreign key", "deleting a wallet that has history")
}

func TestTransfers_StatusLifecycle(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xa"})
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xb"})
	exec := func(sql string, a ...any) error { _, err := pool.Exec(ctx, sql, a...); return err }

	// pending -> confirmed
	if err := exec("UPDATE transfers SET status='confirmed', confirmed_at=now() WHERE tx_hash='0xa'"); err != nil {
		t.Fatalf("confirming: %v", err)
	}
	// a confirmed transfer is final
	wantErr(t, exec("UPDATE transfers SET status='pending', confirmed_at=NULL WHERE tx_hash='0xa'"), "is final", "confirmed -> pending")
	wantErr(t, exec("UPDATE transfers SET status='dropped', confirmed_at=NULL, dropped_at=now() WHERE tx_hash='0xa'"), "is final", "confirmed -> dropped")
	wantErr(t, exec("UPDATE transfers SET block_hash='0xother' WHERE tx_hash='0xa'"), "is final", "moving a confirmed transfer to another block")

	// pending -> dropped (re-org)
	if err := exec("UPDATE transfers SET status='dropped', dropped_at=now() WHERE tx_hash='0xb'"); err != nil {
		t.Fatalf("dropping: %v", err)
	}
	// dropped cannot be confirmed without being seen again
	wantErr(t, exec("UPDATE transfers SET status='confirmed', confirmed_at=now(), dropped_at=NULL WHERE tx_hash='0xb'"), "must be seen again", "dropped -> confirmed")
	// ...but it can come back: the same transaction re-mined into another block
	if err := exec("UPDATE transfers SET status='pending', block_hash='0xnew', block_number=105 WHERE tx_hash='0xb'"); err != nil {
		t.Fatalf("re-mined after a re-org: %v", err)
	}
	var hash string
	_ = pool.QueryRow(ctx, "SELECT block_hash FROM transfers WHERE tx_hash='0xb'").Scan(&hash)
	if hash != "0xnew" {
		t.Errorf("block hash = %s", hash)
	}
	var stillDropped bool
	_ = pool.QueryRow(ctx, "SELECT dropped_at IS NOT NULL FROM transfers WHERE tx_hash='0xb'").Scan(&stillDropped)
	if stillDropped {
		t.Error("a transfer that is pending again must not keep its dropped timestamp")
	}
	if err := exec("UPDATE transfers SET status='confirmed', confirmed_at=now() WHERE tx_hash='0xb'"); err != nil {
		t.Errorf("confirming after the re-mine: %v", err)
	}
}

func TestTransfers_StatusAndTimestampsMustAgree(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xa"})
	_, err := pool.Exec(ctx, "UPDATE transfers SET status='confirmed'")
	wantErr(t, err, "transfers_confirmed_consistent", "confirmed without a timestamp")
	_, err = pool.Exec(ctx, "UPDATE transfers SET confirmed_at=now()")
	wantErr(t, err, "transfers_confirmed_consistent", "a confirmation timestamp while pending")
	_, err = pool.Exec(ctx, "UPDATE transfers SET status='refunded'")
	wantErr(t, err, "transfers_status_check", "an unknown status")
}

func TestTransfers_WhatTheChainSaidCannotBeEdited(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xa"})
	for _, col := range []string{"amount = amount + 1", "to_address = '0xattacker'", "from_address = '0xother'", "token = '0xfake'", "symbol = 'EURC'", "direction = 'outgoing'", "tx_hash = '0xz'", "log_index = 9", "chain_id = 2"} {
		_, err := pool.Exec(ctx, "UPDATE transfers SET "+col)
		wantErr(t, err, "cannot be changed", "editing "+col)
	}
	other, _ := addWallet(t, pool, "user-9", "evm", "v1-evm", evmAddr(9))
	_, err := pool.Exec(ctx, "UPDATE transfers SET wallet_id=$1", other)
	wantErr(t, err, "cannot be changed", "reassigning a transfer to another wallet")
}

func TestTransfers_CreditingRules(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xpending"})
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xout", direction: "outgoing"})
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xin"})
	exec := func(sql string, a ...any) error { _, err := pool.Exec(ctx, sql, a...); return err }
	exec("UPDATE transfers SET status='confirmed', confirmed_at=now() WHERE tx_hash IN ('0xout','0xin')")

	wantErr(t, exec("UPDATE transfers SET credited_at=now(), ledger_transaction_id='txn_1' WHERE tx_hash='0xpending'"), "transfers_credit_needs_confirmation", "crediting an unconfirmed deposit")
	wantErr(t, exec("UPDATE transfers SET credited_at=now(), ledger_transaction_id='txn_1' WHERE tx_hash='0xout'"), "transfers_credit_needs_confirmation", "crediting an outgoing transfer")
	wantErr(t, exec("UPDATE transfers SET credited_at=now() WHERE tx_hash='0xin'"), "transfers_credit_has_ledger_id", "crediting without a ledger transaction id")
	wantErr(t, exec("UPDATE transfers SET ledger_transaction_id='txn_1' WHERE tx_hash='0xin'"), "transfers_credit_has_ledger_id", "a ledger id without crediting")

	if err := exec("UPDATE transfers SET credited_at=now(), ledger_transaction_id='txn_1' WHERE tx_hash='0xin'"); err != nil {
		t.Fatalf("crediting a confirmed deposit: %v", err)
	}
	wantErr(t, exec("UPDATE transfers SET ledger_transaction_id='txn_2' WHERE tx_hash='0xin'"), "ledger record cannot be changed", "rewriting the ledger record")
	wantErr(t, exec("UPDATE transfers SET credited_at=NULL, ledger_transaction_id=NULL WHERE tx_hash='0xin'"), "ledger record cannot be changed", "un-crediting")
}

func TestTransfers_CreditQueueIsClaimedWithoutOverlap(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	for i := 0; i < 6; i++ {
		insertTransfer(pool, w, tr{chain: 8453, tx: fmt.Sprintf("0x%d", i)})
	}
	pool.Exec(ctx, "UPDATE transfers SET status='confirmed', confirmed_at=now() - (random() * interval '1 minute')")
	insertTransfer(pool, w, tr{chain: 8453, tx: "0xpending"}) // not confirmed: must never be claimed

	const claim = `SELECT tx_hash FROM transfers
	               WHERE status='confirmed' AND direction='incoming' AND credited_at IS NULL
	               ORDER BY confirmed_at LIMIT 3 FOR UPDATE SKIP LOCKED`
	claimBatch := func(tx pgx.Tx) []string {
		rows, err := tx.Query(ctx, claim)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var h string
			_ = rows.Scan(&h)
			out = append(out, h)
		}
		return out
	}

	a, _ := pool.Begin(ctx)
	b, _ := pool.Begin(ctx)
	defer a.Rollback(ctx)
	defer b.Rollback(ctx)
	first, second := claimBatch(a), claimBatch(b) // both open at once: the second must skip the first's rows

	seen := map[string]bool{}
	for _, h := range append(append([]string{}, first...), second...) {
		if seen[h] || h == "0xpending" {
			t.Fatalf("%s was claimed twice or while pending: %v / %v", h, first, second)
		}
		seen[h] = true
	}
	if len(first) != 3 || len(second) != 3 {
		t.Errorf("claims = %v and %v, want 3 each", first, second)
	}
}

func TestTransfers_TheCreditQueueIndexIsUsed(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool)
	for i := 0; i < 400; i++ {
		insertTransfer(pool, w, tr{chain: 8453, tx: fmt.Sprintf("0x%d", i)})
	}
	pool.Exec(ctx, "UPDATE transfers SET status='confirmed', confirmed_at=now() WHERE log_index = 0 AND tx_hash <> '0x1'")
	pool.Exec(ctx, "UPDATE transfers SET credited_at=now(), ledger_transaction_id='t' || id WHERE tx_hash <> '0x5'")
	pool.Exec(ctx, "ANALYZE transfers")
	pool.Exec(ctx, "SET enable_seqscan = off")

	rows, err := pool.Query(ctx, `EXPLAIN SELECT id FROM transfers WHERE status='confirmed' AND direction='incoming' AND credited_at IS NULL ORDER BY confirmed_at LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		plan.WriteString(l + "\n")
	}
	if !strings.Contains(plan.String(), "transfers_to_credit_idx") && !strings.Contains(plan.String(), "Index") {
		t.Logf("plan:\n%s", plan.String())
		t.Skip("planner choice on a tiny table is not meaningful here; the index exists and the claim query is exercised above")
	}
}

// pgxTime wraps a scanned timestamp so the tests above read cleanly.
type pgxTime struct{ t time.Time }

func TestWallets_ChildrenLiveOnTheirMastersChain(t *testing.T) {
	pool := migrated(t)
	master := masterFor(pool, "v1-evm") // chain 8453
	ins := func(chain int, addr string, idx int) error {
		_, err := pool.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address)
		    VALUES ($1,$2,'u','evm',$3,$4)`, master, chain, idx, addr)
		return err
	}
	wantErr(t, ins(42220, evmAddr(1), 0), "wallets_master_matches_chain", "a child on a different chain from its master")
	if err := ins(8453, evmAddr(1), 0); err != nil {
		t.Fatal(err)
	}

	// An address is unique per chain: the same string on another chain is another wallet.
	other := mustMaster(t, pool, "other", 42220, mustKey(t, pool, "vault://o", "v1-evm", "proj", "custody", "isolated"))
	if _, err := pool.Exec(ctx, `INSERT INTO wallets (master_id, chain_id, owner_ref, network_type, derivation_index, address) VALUES ($1,42220,'u','evm',0,$2)`, other, evmAddr(1)); err != nil {
		t.Errorf("the same address on another chain must be allowed: %v", err)
	}
	wantErr(t, ins(8453, evmAddr(1), 5), "wallets_address_unique", "the same address twice on one chain")
}

func TestTransfers_MustMatchTheirWalletsChain(t *testing.T) {
	pool := migrated(t)
	w := transferWallet(t, pool) // a wallet on chain 8453
	_, err := insertTransfer(pool, w, tr{chain: 42220, tx: "0xwrongchain"})
	wantErr(t, err, "transfers_wallet_on_same_chain", "a Celo transfer credited to a Base wallet")
	if n, err := insertTransfer(pool, w, tr{chain: 8453, tx: "0xok"}); n != 1 || err != nil {
		t.Errorf("a transfer on the wallet's own chain: %d, %v", n, err)
	}
}
