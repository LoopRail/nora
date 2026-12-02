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
	chain := domain.Chain{ChainID: 1, Name: "test", Tokens: []domain.Token{{Symbol: "USDC", Address: usdc}}}
	return NewEVMListener(chain, reg, pub, st, nil), st, pub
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

const (
	arcERC20   = "0x3600000000000000000000000000000000000000"
	arcEmitter = "0xffffFFFfFFffffffffffffffFfFFFfffFFFfFFfE"
)

func newTestArc(reg *fakeRegistry) (*EVMListener, *fakeStore, *fakePub) {
	st, pub := &fakeStore{}, &fakePub{}
	chain := domain.Chain{ChainID: 5042, Name: "arc", Tokens: []domain.Token{{
		Symbol: "USDC", Address: arcERC20, Decimals: 6, EventAddress: arcEmitter, EventDecimals: 18,
	}}}
	return NewEVMListener(chain, reg, pub, st, nil), st, pub
}

func logWithAmount(emitter, from, to string, amount *big.Int) ethtypes.Log {
	l := transferLog(emitter, from, to)
	l.Data = common.LeftPadBytes(amount.Bytes(), 32)
	return l
}

func TestArc_NativeSendIsCountedFromSystemEmitterAndScaled(t *testing.T) {
	l, _, pub := newTestArc(&fakeRegistry{addrs: map[string]bool{watched: true}})

	// 2.5 USDC at the emitter's 18-decimal precision.
	amount, _ := new(big.Int).SetString("2500000000000000000", 10)
	if err := l.handleLog(context.Background(), logWithAmount(arcEmitter, other, watched, amount)); err != nil {
		t.Fatal(err)
	}
	if pub.count() != 1 {
		t.Fatalf("events = %d, want 1", pub.count())
	}
	ev := pub.first()
	if ev.Amount.Int64() != 2_500_000 {
		t.Errorf("amount = %s, want 2500000 (6 decimals)", ev.Amount)
	}
	if string(ev.Token) != common.HexToAddress(arcERC20).Hex() {
		t.Errorf("token = %s, want the ERC-20 address, not the emitter", ev.Token)
	}
}

func TestArc_ERC20LogIsIgnoredSoTransfersAreNotCountedTwice(t *testing.T) {
	l, _, pub := newTestArc(&fakeRegistry{addrs: map[string]bool{watched: true}})

	// A single ERC-20 transfer() emits one log from each contract; only the
	// emitter's must count.
	_ = l.handleLog(context.Background(), logWithAmount(arcEmitter, other, watched, big.NewInt(1_000_000_000_000)))
	_ = l.handleLog(context.Background(), logWithAmount(arcERC20, other, watched, big.NewInt(1)))

	if pub.count() != 1 {
		t.Errorf("events = %d, want exactly 1", pub.count())
	}
}

func TestArc_SubscriptionAndQueriesTargetTheEmitter(t *testing.T) {
	l, _, _ := newTestArc(&fakeRegistry{})
	addrs := l.tokenAddresses()
	if len(addrs) != 1 || addrs[0] != common.HexToAddress(arcEmitter) {
		t.Errorf("tokenAddresses = %v, want only the system emitter", addrs)
	}
}

func TestEVMHandleLog_IgnoresZeroAndDustAmounts(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	_ = l.handleLog(context.Background(), logWithAmount(usdc, other, watched, big.NewInt(0)))
	if pub.count() != 0 {
		t.Error("zero-value transfer (address-poisoning pattern) must be ignored")
	}

	arc, _, arcPub := newTestArc(&fakeRegistry{addrs: map[string]bool{watched: true}})
	_ = arc.handleLog(context.Background(), logWithAmount(arcEmitter, other, watched, big.NewInt(999_999_999_999))) // < 1e12
	if arcPub.count() != 0 {
		t.Error("sub-micro dust truncating to zero must be ignored")
	}
}

func TestEVMTokenAddresses_DeduplicatesSharedEmitters(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	l.chain.Tokens = []domain.Token{
		{Symbol: "A", Address: usdc, Decimals: 6},
		{Symbol: "B", Address: other, Decimals: 6, EventAddress: usdc},
	}
	if got := l.tokenAddresses(); len(got) != 1 {
		t.Errorf("tokenAddresses = %v, want 1 unique emitter", got)
	}
}

func TestEVMHandleLog_SameLogReadTwiceIsReportedOnce(t *testing.T) {
	l, st, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	log := transferLog(usdc, other, watched)
	log.BlockHash = common.HexToHash("0xb1")

	// e.g. the live subscription and the gap-fill scan both deliver it
	for i := 0; i < 3; i++ {
		if err := l.handleLog(context.Background(), log); err != nil {
			t.Fatal(err)
		}
	}
	if pub.count() != 1 || st.pendingCount() != 1 {
		t.Errorf("published %d times, saved %d times; want once each", pub.count(), st.pendingCount())
	}
}

func TestEVMHandleLog_ReorgedTransactionInANewBlockIsReportedAgain(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	first := transferLog(usdc, other, watched)
	first.BlockHash = common.HexToHash("0xb1")
	replacement := first // same tx and log index, re-mined into a different block
	replacement.BlockHash = common.HexToHash("0xb2")
	replacement.BlockNumber = 11

	_ = l.handleLog(context.Background(), first)
	_ = l.handleLog(context.Background(), replacement)
	if pub.count() != 2 {
		t.Errorf("published %d times; the same tx in a different block after a re-org is a new event", pub.count())
	}
}

func TestEVMHandleLog_DifferentLogsOfOneTransactionAreNotMerged(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	a, b := transferLog(usdc, other, watched), transferLog(usdc, other, watched)
	a.Index, b.Index = 0, 1
	_ = l.handleLog(context.Background(), a)
	_ = l.handleLog(context.Background(), b)
	if pub.count() != 2 {
		t.Errorf("published %d times, want 2 (distinct log indexes)", pub.count())
	}
}

func TestEVMHandleLog_AFailedLookupDoesNotMarkTheLogHandled(t *testing.T) {
	reg := &fakeRegistry{addrs: map[string]bool{watched: true}, err: errors.New("redis down")}
	l, _, pub := newTestEVM(reg)
	log := transferLog(usdc, other, watched)

	if err := l.handleLog(context.Background(), log); err == nil {
		t.Fatal("expected the lookup error")
	}
	reg.err = nil // Redis is back; the retry must not be swallowed as a duplicate
	if err := l.handleLog(context.Background(), log); err != nil || pub.count() != 1 {
		t.Errorf("retry: err=%v published=%d, want 1", err, pub.count())
	}
}

func TestEVMClaim_IsBounded(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	for i := 0; i < maxSeenLogs+50; i++ {
		lg := transferLog(usdc, other, watched)
		lg.Index = uint(i)
		l.claim(lg)
	}
	l.mu.Lock()
	n := len(l.seen)
	l.mu.Unlock()
	if n > maxSeenLogs {
		t.Errorf("seen set grew to %d, cap %d", n, maxSeenLogs)
	}
}
