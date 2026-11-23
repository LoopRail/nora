package persistence

import (
	"context"
	"math/big"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LoopRail/nora/internal/domain"
)

func newTestClient(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rc.Close() })
	return rc
}

func TestAddressRegistry_EVMCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	r := NewRedisAddressStore(newTestClient(t))

	if err := r.AddAddress(ctx, 1, "0xAbCdEf0000000000000000000000000000000001"); err != nil {
		t.Fatal(err)
	}
	ok, err := r.HasAddress(ctx, 1, "0xABCDEF0000000000000000000000000000000001")
	if err != nil || !ok {
		t.Errorf("HasAddress = %v, %v; want true", ok, err)
	}
}

func TestAddressRegistry_SolanaPreservesCase(t *testing.T) {
	ctx := context.Background()
	r := NewRedisAddressStore(newTestClient(t))
	const addr = "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932"

	if err := r.AddAddress(ctx, 2, addr); err != nil {
		t.Fatal(err)
	}
	list, err := r.ListAddresses(ctx, 2)
	if err != nil || len(list) != 1 || list[0] != addr {
		t.Errorf("ListAddresses = %v, %v; want [%s]", list, err, addr)
	}
	if err := r.RemoveAddress(ctx, 2, addr); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.HasAddress(ctx, 2, addr); ok {
		t.Error("address still present after removal")
	}
}

func TestBlockStore_LastBlockRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := NewRedisBlockStore(newTestClient(t))

	if got, err := s.LoadLastBlock(ctx, 1); err != nil || got != 0 {
		t.Fatalf("empty LoadLastBlock = %d, %v", got, err)
	}
	if err := s.SaveLastBlock(ctx, 1, 42); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LoadLastBlock(ctx, 1); got != 42 {
		t.Errorf("got %d, want 42", got)
	}
}

func TestBlockStore_PendingKeyedByLogIndex(t *testing.T) {
	ctx := context.Background()
	s := NewRedisBlockStore(newTestClient(t))

	mk := func(idx uint) domain.TransferEvent {
		return domain.TransferEvent{TxHash: "0xtx", LogIndex: idx, ChainID: 1, Amount: big.NewInt(int64(idx) + 1)}
	}
	for _, idx := range []uint{0, 1} {
		if err := s.SavePending(ctx, 1, mk(idx)); err != nil {
			t.Fatal(err)
		}
	}

	pending, err := s.LoadPending(ctx, 1)
	if err != nil || len(pending) != 2 {
		t.Fatalf("LoadPending = %d events, %v; want 2", len(pending), err)
	}

	if err := s.DeletePending(ctx, 1, "0xtx", 0); err != nil {
		t.Fatal(err)
	}
	pending, _ = s.LoadPending(ctx, 1)
	if len(pending) != 1 || pending[0].LogIndex != 1 {
		t.Errorf("after delete: %+v", pending)
	}
}

func TestBlockStore_DeletePendingRemovesLegacyField(t *testing.T) {
	ctx := context.Background()
	rc := newTestClient(t)
	s := NewRedisBlockStore(rc)

	if err := rc.HSet(ctx, "chain:1:pending", "0xold", `{"tx_hash":"0xold","amount":1}`).Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePending(ctx, 1, "0xold", 0); err != nil {
		t.Fatal(err)
	}
	if pending, _ := s.LoadPending(ctx, 1); len(pending) != 0 {
		t.Errorf("legacy entry not removed: %+v", pending)
	}
}

func TestBlockStore_StatsAndClear(t *testing.T) {
	ctx := context.Background()
	s := NewRedisBlockStore(newTestClient(t))

	_ = s.SaveLastBlock(ctx, 1, 1)
	_ = s.SaveLastBlock(ctx, 2, 1)
	_ = s.SavePending(ctx, 1, domain.TransferEvent{TxHash: "a", Amount: big.NewInt(1)})

	blocks, pendings, err := s.Stats(ctx)
	if err != nil || blocks != 2 || pendings != 1 {
		t.Fatalf("Stats = %d, %d, %v; want 2, 1", blocks, pendings, err)
	}

	if err := s.ClearChainState(ctx, 1); err != nil {
		t.Fatal(err)
	}
	blocks, pendings, _ = s.Stats(ctx)
	if blocks != 1 || pendings != 0 {
		t.Errorf("after clear: %d, %d; want 1, 0", blocks, pendings)
	}
}

func seedLegacy(t *testing.T, rc *redis.Client) {
	t.Helper()
	ctx := context.Background()
	rc.SAdd(ctx, "watched:1", "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")
	rc.HSet(ctx, "chain:1", "last_block", 123)
	rc.HSet(ctx, "chain:1:pending", "sigA:0", `{"tx_hash":"sigA","log_index":0,"chain_id":1,"amount":5,"memo":"keep"}`)
}

func TestMigrateChainID_MovesAllStateAndRewritesPending(t *testing.T) {
	ctx := context.Background()
	rc := newTestClient(t)
	seedLegacy(t, rc)

	moved, err := MigrateChainID(ctx, rc, 1, 800000001)
	if err != nil || moved != 3 {
		t.Fatalf("MigrateChainID = %d, %v; want 3 keys", moved, err)
	}

	for _, old := range []string{"watched:1", "chain:1", "chain:1:pending"} {
		if n, _ := rc.Exists(ctx, old).Result(); n != 0 {
			t.Errorf("%s still exists", old)
		}
	}
	if m, _ := rc.SMembers(ctx, "watched:800000001").Result(); len(m) != 1 {
		t.Errorf("watched set = %v", m)
	}
	if v, _ := rc.HGet(ctx, "chain:800000001", "last_block").Result(); v != "123" {
		t.Errorf("cursor = %q", v)
	}

	store := NewRedisBlockStore(rc)
	pending, err := store.LoadPending(ctx, 800000001)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	if pending[0].ChainID != 800000001 || pending[0].Memo != "keep" || pending[0].Amount.Int64() != 5 {
		t.Errorf("pending event not rewritten faithfully: %+v", pending[0])
	}
}

func TestMigrateChainID_IsIdempotent(t *testing.T) {
	ctx := context.Background()
	rc := newTestClient(t)
	seedLegacy(t, rc)

	if _, err := MigrateChainID(ctx, rc, 1, 800000001); err != nil {
		t.Fatal(err)
	}
	moved, err := MigrateChainID(ctx, rc, 1, 800000001)
	if err != nil || moved != 0 {
		t.Errorf("second run = %d, %v; want 0, nil", moved, err)
	}
	if v, _ := rc.HGet(ctx, "chain:800000001", "last_block").Result(); v != "123" {
		t.Errorf("data changed by re-run: cursor = %q", v)
	}
}

func TestMigrateChainID_RefusesToClobberExistingData(t *testing.T) {
	ctx := context.Background()
	rc := newTestClient(t)
	seedLegacy(t, rc)
	rc.HSet(ctx, "chain:800000001", "last_block", 999) // the new id already has state

	if _, err := MigrateChainID(ctx, rc, 1, 800000001); err == nil {
		t.Fatal("expected a conflict error")
	}
	// Nothing may have been moved or overwritten.
	if v, _ := rc.HGet(ctx, "chain:800000001", "last_block").Result(); v != "999" {
		t.Errorf("destination overwritten: %q", v)
	}
	for _, k := range []string{"watched:1", "chain:1", "chain:1:pending"} {
		if n, _ := rc.Exists(ctx, k).Result(); n != 1 {
			t.Errorf("%s was removed despite the conflict", k)
		}
	}
}

func TestMigrateChainID_NothingToMigrate(t *testing.T) {
	rc := newTestClient(t)
	moved, err := MigrateChainID(context.Background(), rc, 1, 800000001)
	if err != nil || moved != 0 {
		t.Errorf("empty redis: %d, %v", moved, err)
	}
	if moved, err := MigrateChainID(context.Background(), rc, 5, 5); err != nil || moved != 0 {
		t.Errorf("same id: %d, %v", moved, err)
	}
}

func TestMigrateChainID_PartialStateFromACrashIsCompleted(t *testing.T) {
	ctx := context.Background()
	rc := newTestClient(t)
	seedLegacy(t, rc)
	// A previous run got as far as the watched set.
	if err := rc.Rename(ctx, "watched:1", "watched:800000001").Err(); err != nil {
		t.Fatal(err)
	}

	moved, err := MigrateChainID(ctx, rc, 1, 800000001)
	if err != nil || moved != 2 {
		t.Fatalf("resume = %d, %v; want 2", moved, err)
	}
	if n, _ := rc.Exists(ctx, "chain:800000001:pending").Result(); n != 1 {
		t.Error("pending not migrated on resume")
	}
}
