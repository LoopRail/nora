package application

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// fakeTransfers implements only Record; any other call panics, which would be a bug in the recorder.
type fakeTransfers struct {
	ports.TransferRepository
	mu      sync.Mutex
	calls   int
	symbols []string
	record  func(call int, ev domain.TransferEvent) (ports.RecordResult, error)
}

func (f *fakeTransfers) Record(_ context.Context, ev domain.TransferEvent, symbol string) (ports.RecordResult, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.symbols = append(f.symbols, symbol)
	f.mu.Unlock()
	if f.record == nil {
		return ports.RecordResult{Created: true}, nil
	}
	return f.record(n, ev)
}

const (
	usdcBase = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	solMint  = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
)

var recChains = map[string]domain.Chain{
	"base": {Name: "base", ChainID: 8453, NetworkType: domain.EVM, Tokens: []domain.Token{
		{Symbol: "USDC", Address: usdcBase, Decimals: 6},
		// Arc-style: transfers are logged by a system emitter, not by the token.
		{Symbol: "ARC", Address: "0x3600000000000000000000000000000000000000", EventAddress: "0x1800000000000000000000000000000000000000", Decimals: 6, EventDecimals: 18},
	}},
	"solana": {Name: "solana", ChainID: 800_000_001, NetworkType: domain.SVM, Tokens: []domain.Token{{Symbol: "USDC", Address: solMint, Decimals: 6}}},
}

func recEvent(chain int64, token string) domain.TransferEvent {
	return domain.TransferEvent{TxHash: "0xabc", ChainID: chain, Token: domain.Address(token), Amount: big.NewInt(5), Direction: domain.Incoming, Status: domain.Confirmed}
}

// newRecorder returns a recorder whose waits are recorded, not slept.
func newRecorder(f *fakeTransfers, waits *[]time.Duration) *TransferRecorder {
	r := NewTransferRecorder(f, recChains, RetryPolicy{Initial: time.Second, Max: 8 * time.Second})
	r.sleep = func(ctx context.Context, d time.Duration) error {
		if waits != nil {
			*waits = append(*waits, d)
		}
		return ctx.Err()
	}
	return r
}

func TestRecorder_FindsTheSymbolFromTheConfiguredToken(t *testing.T) {
	tests := []struct {
		name   string
		chain  int64
		token  string
		symbol string
	}{
		{"the token contract", 8453, usdcBase, "USDC"},
		{"EVM addresses ignore case", 8453, "0x833589FCD6EDB6E08F4C7C32D4F71B54BDA02913", "USDC"},
		{"EVM addresses in lower case", 8453, "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", "USDC"},
		{"a system emitter (Arc)", 8453, "0x1800000000000000000000000000000000000000", "ARC"},
		{"a Solana mint", 800_000_001, solMint, "USDC"},
	}
	for _, tt := range tests {
		f := &fakeTransfers{}
		if err := newRecorder(f, nil).Handle(context.Background(), recEvent(tt.chain, tt.token)); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if len(f.symbols) != 1 || f.symbols[0] != tt.symbol {
			t.Errorf("%s: recorded with symbol %v, want %s", tt.name, f.symbols, tt.symbol)
		}
	}
}

func TestRecorder_RefusesWhatItCannotNameWithoutTouchingTheDatabase(t *testing.T) {
	for name, ev := range map[string]domain.TransferEvent{
		"a token that is not configured":   recEvent(8453, "0xdeadbeef00000000000000000000000000000000"),
		"a chain that is not configured":   recEvent(1, usdcBase),
		"a Solana mint in the wrong case":  recEvent(800_000_001, "epjfwdd5aufqsseqm2qn1xzybapc8g4wegGkzwytdt1v"),
		"an EVM token on the Solana chain": recEvent(800_000_001, usdcBase),
	} {
		f := &fakeTransfers{}
		err := newRecorder(f, nil).Handle(context.Background(), ev)
		if !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
		if f.calls != 0 {
			t.Errorf("%s: the database was called", name)
		}
	}
}

func TestRecorder_AnUnknownWalletIsNotAnError(t *testing.T) {
	f := &fakeTransfers{record: func(int, domain.TransferEvent) (ports.RecordResult, error) {
		return ports.RecordResult{}, fmt.Errorf("%w: 0xabc", domain.ErrUnknownWallet)
	}}
	if err := newRecorder(f, nil).Handle(context.Background(), recEvent(8453, usdcBase)); err != nil {
		t.Errorf("an address that is not ours (e.g. one added with `nora watch`) must be skipped quietly: %v", err)
	}
	if f.calls != 1 {
		t.Errorf("%d calls; it must not retry", f.calls)
	}
}

func TestRecorder_PermanentFailuresAreReportedAndNotRetried(t *testing.T) {
	for _, target := range []error{domain.ErrChainNotActive, domain.ErrTransferMismatch, domain.ErrInvalid} {
		f := &fakeTransfers{record: func(int, domain.TransferEvent) (ports.RecordResult, error) {
			return ports.RecordResult{}, fmt.Errorf("%w: detail", target)
		}}
		var waits []time.Duration
		err := newRecorder(f, &waits).Handle(context.Background(), recEvent(8453, usdcBase))
		if !errors.Is(err, target) {
			t.Errorf("%v: err = %v, want it to wrap the cause so the caller can alert", target, err)
		}
		if f.calls != 1 || len(waits) != 0 {
			t.Errorf("%v: %d calls, %d waits; retrying cannot fix it", target, f.calls, len(waits))
		}
	}
}

func TestRecorder_RetriesWithBackoffUntilTheDatabaseReturns(t *testing.T) {
	f := &fakeTransfers{record: func(n int, _ domain.TransferEvent) (ports.RecordResult, error) {
		if n <= 6 {
			return ports.RecordResult{}, errors.New("connection refused")
		}
		return ports.RecordResult{Created: true}, nil
	}}
	var waits []time.Duration
	if err := newRecorder(f, &waits).Handle(context.Background(), recEvent(8453, usdcBase)); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{1, 2, 4, 8, 8, 8}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v", waits)
	}
	for i, w := range want {
		if waits[i] != w*time.Second {
			t.Errorf("wait %d = %v, want %v (doubling, capped at 8s)", i, waits[i], w*time.Second)
		}
	}
	if f.calls != 7 {
		t.Errorf("%d attempts, want 7", f.calls)
	}
}

func TestRecorder_ShutdownDuringAnOutageSaysTheEventWasNotStored(t *testing.T) {
	f := &fakeTransfers{record: func(int, domain.TransferEvent) (ports.RecordResult, error) {
		return ports.RecordResult{}, errors.New("connection refused")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	r := NewTransferRecorder(f, recChains, RetryPolicy{Initial: time.Hour, Max: time.Hour})
	done := make(chan error, 1)
	go func() { done <- r.Handle(ctx, recEvent(8453, usdcBase)) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an event that was not stored must be reported, not dropped silently")
		}
		if got := err.Error(); !strings.Contains(got, "0xabc") || !strings.Contains(got, "not recorded") {
			t.Errorf("message = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Handle did not stop when its context was cancelled")
	}
}

// --- WatchListSyncer.Run ---------------------------------------------------------------------

type fakeWatchWallets struct {
	ports.WalletRepository
	syncs atomic.Int32
	fail  atomic.Bool
}

func (f *fakeWatchWallets) WatchAddresses(context.Context, int64) ([]string, error) {
	f.syncs.Add(1)
	if f.fail.Load() {
		return nil, errors.New("database down")
	}
	return []string{"0x00000000000000000000000000000000000000aa"}, nil
}

func regKey(chain int64, addr string) string { return fmt.Sprintf("%d:%s", chain, addr) }

type fakeRegistry struct {
	ports.AddressRegistry
	mu   sync.Mutex
	have map[string]bool
}

func (f *fakeRegistry) HasAddress(_ context.Context, c int64, a string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.have[regKey(c, a)], nil
}
func (f *fakeRegistry) AddAddress(_ context.Context, c int64, a string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.have[regKey(c, a)] = true
	return nil
}

func TestWatchListSyncer_RunSyncsAtOnceThenPeriodicallyAndStops(t *testing.T) {
	w := &fakeWatchWallets{}
	reg := &fakeRegistry{have: map[string]bool{}}
	s := NewWatchListSyncer(w, reg, map[string]domain.Chain{"base": recChains["base"]})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, 20*time.Millisecond); close(done) }()

	deadline := time.After(3 * time.Second)
	for w.syncs.Load() < 4 {
		select {
		case <-deadline:
			t.Fatalf("only %d syncs; it must run at once and then on every tick", w.syncs.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if has, _ := reg.HasAddress(ctx, 8453, "0x00000000000000000000000000000000000000aa"); !has {
		t.Error("the first sync must add the address")
	}

	// A database outage is logged and survived; the loop keeps going and recovers.
	w.fail.Store(true)
	before := w.syncs.Load()
	time.Sleep(100 * time.Millisecond)
	if w.syncs.Load() <= before {
		t.Error("the syncer must keep trying through an outage")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop when its context was cancelled")
	}
}
