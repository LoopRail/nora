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
