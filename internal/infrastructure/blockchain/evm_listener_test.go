package blockchain

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

type fakeRegistry struct {
	addrs map[string]bool
	list  []string
	err   error
}

func (f *fakeRegistry) AddAddress(context.Context, int64, string) error    { return nil }
func (f *fakeRegistry) RemoveAddress(context.Context, int64, string) error { return nil }
func (f *fakeRegistry) HasAddress(_ context.Context, _ int64, a string) (bool, error) {
	return f.addrs[a], f.err
}
func (f *fakeRegistry) ListAddresses(context.Context, int64) ([]string, error) {
	return f.list, f.err
}

type fakeStore struct {
	mu      sync.Mutex
	pending []domain.TransferEvent
	saved   uint64
	loaded  uint64
}

func (f *fakeStore) LoadLastBlock(context.Context, int64) (uint64, error) { return f.loaded, nil }
func (f *fakeStore) SaveLastBlock(_ context.Context, _ int64, b uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = b
	return nil
}

func (f *fakeStore) savedBlock() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saved
}

func (f *fakeStore) pendingCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pending)
}
func (f *fakeStore) SavePending(_ context.Context, _ int64, e domain.TransferEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = append(f.pending, e)
	return nil
}
func (f *fakeStore) LoadPending(context.Context, int64) ([]domain.TransferEvent, error) {
	return f.pending, nil
}
func (f *fakeStore) DeletePending(context.Context, int64, string, uint) error { return nil }
func (f *fakeStore) Stats(context.Context) (int64, int64, error)              { return 0, 0, nil }
func (f *fakeStore) ClearChainState(context.Context, int64) error             { return nil }

type fakePub struct {
	mu     sync.Mutex
	events []domain.TransferEvent
}

func (f *fakePub) Publish(_ context.Context, e domain.TransferEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
	return nil
}

func (f *fakePub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakePub) first() domain.TransferEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.events[0]
}

const (
	usdc    = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	watched = "0x00000000000000000000000000000000000000aa"
	other   = "0x00000000000000000000000000000000000000bb"
)

func transferLog(token, from, to string) ethtypes.Log {
	return ethtypes.Log{
		Address:     common.HexToAddress(token),
		Topics:      []common.Hash{transferTopic, common.HexToHash(from), common.HexToHash(to)},
		Data:        common.LeftPadBytes(big.NewInt(1_000_000).Bytes(), 32),
		BlockNumber: 10,
		TxHash:      common.HexToHash("0x1"),
	}
}

func newTestEVM(reg *fakeRegistry) (*EVMListener, *fakeStore, *fakePub) {
	st, pub := &fakeStore{}, &fakePub{}
	chain := config.ChainConfig{ChainID: 1, Name: "test", Tokens: []domain.Token{{Symbol: "USDC", Address: usdc}}}
	return NewEVMListener(chain, reg, pub, st, nil, false), st, pub
}

func TestEVMHandleLog_IncomingWatched(t *testing.T) {
	l, st, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})

	if err := l.handleLog(context.Background(), transferLog(usdc, other, watched)); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 1 || pub.events[0].Direction != domain.Incoming || pub.events[0].Amount.Int64() != 1_000_000 {
		t.Fatalf("events: %+v", pub.events)
	}
	if len(st.pending) != 1 {
		t.Errorf("pending saved: %d", len(st.pending))
	}
	if l.getLastBlock() != 10 {
		t.Errorf("last block = %d, want 10", l.getLastBlock())
	}
}

func TestEVMHandleLog_IgnoresUnconfiguredToken(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})

	fake := "0x00000000000000000000000000000000deadbeef"
	if err := l.handleLog(context.Background(), transferLog(fake, other, watched)); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 0 {
		t.Errorf("fake token produced %d events", len(pub.events))
	}
}

func TestEVMHandleLog_IgnoresRemovedAndUnwatched(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})

	removed := transferLog(usdc, other, watched)
	removed.Removed = true
	_ = l.handleLog(context.Background(), removed)
	_ = l.handleLog(context.Background(), transferLog(usdc, other, other))

	if len(pub.events) != 0 {
		t.Errorf("got %d events, want 0", len(pub.events))
	}
}

func TestEVMHandleLog_LookupErrorDoesNotAdvance(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{err: errors.New("redis down")})

	if err := l.handleLog(context.Background(), transferLog(usdc, other, watched)); err == nil {
		t.Fatal("expected error")
	}
	if len(pub.events) != 0 || l.getLastBlock() != 0 {
		t.Errorf("state changed on error: events=%d block=%d", len(pub.events), l.getLastBlock())
	}
}

func TestEVMFlushIfDirty_RestoresDirtyOnFailure(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	l.setLastBlock(5)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // shutdown flush runs with a cancelled ctx and must still save
	l.flushIfDirty(ctx)

	if l.store.(*fakeStore).saved != 5 {
		t.Errorf("saved = %d, want 5", l.store.(*fakeStore).saved)
	}
}

func TestIsArchiveLimitError(t *testing.T) {
	if !isArchiveLimitError(errors.New("403 Forbidden")) || !isArchiveLimitError(errors.New("Archive nodes only")) {
		t.Error("expected archive errors to match")
	}
	if isArchiveLimitError(errors.New("request id 14031 failed")) {
		t.Error("unrelated error matched")
	}
}
