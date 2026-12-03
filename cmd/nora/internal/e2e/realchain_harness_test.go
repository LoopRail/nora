package e2e

import (
	"context"
	"crypto/ecdsa"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/redis/go-redis/v9"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/infrastructure/persistence"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
)

type mode string

const (
	modeWS   mode = "websocket" // live log subscription + gap-fill safety net
	modePoll mode = "poll"      // no wss endpoint: eth_getLogs polling
)

var bothModes = []mode{modeWS, modePoll}

// fastTiming keeps the real code paths but makes them tick in milliseconds.
var fastTiming = blockchain.Timing{
	EVMPoll:      50 * time.Millisecond,
	EVMGapFill:   200 * time.Millisecond,
	ConfirmCheck: 100 * time.Millisecond,
}

// waitFor is like waitUntil with a caller-chosen deadline.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", d, what)
}

// indexer is the real indexing stack for one EVM chain: the real listener and
// confirmation tracker from the blockchain adapter, the real Redis-backed block
// store and address registry (on miniredis), and the real event channel. Only
// Redis is simulated; the chain is a real node.
type indexer struct {
	t        *testing.T
	d        *devChain
	chain    domain.Chain
	rc       *redis.Client
	store    *persistence.RedisBlockStore
	registry *persistence.RedisAddressRegistry
	pub      *pubsub.ChannelPublisher

	// timing and the wait deadline are overridable for slow public networks (live tests).
	timing  blockchain.Timing
	timeout time.Duration

	mu       sync.Mutex
	events   []domain.TransferEvent
	sink     eventSink // optional: stores each event, as `nora indexer` does
	sinkErrs []error
	drain    sync.WaitGroup

	cancel  context.CancelFunc
	running sync.WaitGroup
}

func newIndexer(t *testing.T, d *devChain, tokens []domain.Token, m mode, confirmations int) *indexer {
	t.Helper()
	chain := domain.Chain{
		Name: "anvil", ChainID: anvilChainID, NetworkType: domain.EVM, Confirmations: confirmations,
		RPC:    domain.RPC{HTTP: d.HTTPURL},
		Tokens: tokens,
	}
	if m == modeWS {
		chain.RPC.WSS = d.WSURL
	}
	ix := newIndexerOnChain(t, chain)
	ix.d = d
	return ix
}

// newIndexerOnChain builds the indexing stack for any chain definition, including
// real public networks.
func newIndexerOnChain(t *testing.T, chain domain.Chain) *indexer {
	t.Helper()
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rc.Close() })

	ix := &indexer{
		t: t, chain: chain, rc: rc, timing: fastTiming, timeout: 10 * time.Second,
		store:    persistence.NewRedisBlockStore(rc),
		registry: persistence.NewRedisAddressStore(rc),
		pub:      pubsub.NewChannelPublisher(1000),
	}

	ix.drain.Add(1)
	go func() {
		defer ix.drain.Done()
		for ev := range ix.pub.C() {
			ix.mu.Lock()
			ix.events = append(ix.events, ev)
			sink := ix.sink
			ix.mu.Unlock()
			if sink != nil {
				if err := sink.Handle(context.Background(), ev); err != nil {
					ix.mu.Lock()
					ix.sinkErrs = append(ix.sinkErrs, err)
					ix.mu.Unlock()
				}
			}
		}
	}()
	t.Cleanup(func() {
		ix.stop()
		ix.pub.Close()
		ix.drain.Wait()
	})
	return ix
}

// eventSink stores events; *application.TransferRecorder is the real one.
type eventSink interface {
	Handle(ctx context.Context, ev domain.TransferEvent) error
}

// handle makes the indexer store every event it reports, like the real command. Call it
// before start.
func (ix *indexer) handle(s eventSink) {
	ix.mu.Lock()
	ix.sink = s
	ix.mu.Unlock()
}

func (ix *indexer) sinkErrors() []error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return append([]error(nil), ix.sinkErrs...)
}

func usdcToken(addr common.Address) []domain.Token {
	return []domain.Token{{Symbol: "USDC", Address: addr.Hex(), Decimals: 6}}
}

// start launches the listener and confirmation tracker, as `nora indexer` does.
func (ix *indexer) start() {
	ix.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ix.cancel = cancel

	deps := blockchain.Deps{Watched: ix.registry, Publisher: ix.pub, Store: ix.store, Timing: ix.timing}
	listener, err := blockchain.NewListener(ix.chain, deps)
	if err != nil {
		cancel()
		ix.t.Fatal(err)
	}
	tracker := blockchain.NewConfirmationTracker(ix.chain, ix.store, ix.pub, ix.timing)

	ix.running.Add(1)
	go func() { defer ix.running.Done(); _ = listener.Start(ctx) }()
	if tracker != nil { // none for networks whose transactions are final on arrival (Stellar)
		ix.running.Add(1)
		go func() { defer ix.running.Done(); _ = tracker.Start(ctx) }()
	}
}

// stop shuts the indexer down gracefully, which also flushes the block cursor.
func (ix *indexer) stop() {
	if ix.cancel == nil {
		return
	}
	ix.cancel()
	ix.running.Wait()
	ix.cancel = nil
}

// startAndWaitReady starts a fresh indexer and waits until it has initialised its
// cursor at the chain head. Anything mined after this returns is "new".
func (ix *indexer) startAndWaitReady() {
	ix.t.Helper()
	ix.start()
	waitFor(ix.t, 10*time.Second, "the listener to initialise its cursor", func() bool {
		n, _ := ix.store.LoadLastBlock(context.Background(), ix.chain.ChainID)
		return n > 0
	})
}

func (ix *indexer) watch(addr string) {
	ix.t.Helper()
	if err := ix.registry.AddAddress(context.Background(), ix.chain.ChainID, addr); err != nil {
		ix.t.Fatal(err)
	}
}

func (ix *indexer) unwatch(addr string) {
	ix.t.Helper()
	if err := ix.registry.RemoveAddress(context.Background(), ix.chain.ChainID, addr); err != nil {
		ix.t.Fatal(err)
	}
}

func (ix *indexer) snapshot() []domain.TransferEvent {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return append([]domain.TransferEvent(nil), ix.events...)
}

func (ix *indexer) waitEvent(what string, pred func(domain.TransferEvent) bool) domain.TransferEvent {
	ix.t.Helper()
	var got domain.TransferEvent
	waitFor(ix.t, ix.timeout, what, func() bool {
		for _, e := range ix.snapshot() {
			if pred(e) {
				got = e
				return true
			}
		}
		return false
	})
	return got
}

func (ix *indexer) pendingInStore() []domain.TransferEvent {
	ix.t.Helper()
	p, err := ix.store.LoadPending(context.Background(), ix.chain.ChainID)
	if err != nil {
		ix.t.Fatal(err)
	}
	return p
}

func (ix *indexer) waitPendingCount(n int) {
	ix.t.Helper()
	waitFor(ix.t, ix.timeout, "the pending set to reach the expected size", func() bool { return len(ix.pendingInStore()) == n })
}

func (ix *indexer) cursor() uint64 {
	n, err := ix.store.LoadLastBlock(context.Background(), ix.chain.ChainID)
	if err != nil {
		ix.t.Fatal(err)
	}
	return n
}

// eventsFor returns every event (pending and confirmed) for a transaction.
func (ix *indexer) eventsFor(tx common.Hash) []domain.TransferEvent {
	var out []domain.TransferEvent
	for _, e := range ix.snapshot() {
		if e.TxHash == tx.Hex() {
			out = append(out, e)
		}
	}
	return out
}

func isTx(h common.Hash, st domain.EventStatus) func(domain.TransferEvent) bool {
	return func(e domain.TransferEvent) bool { return e.TxHash == h.Hex() && e.Status == st }
}

func isLog(h common.Hash, logIndex uint, st domain.EventStatus) func(domain.TransferEvent) bool {
	return func(e domain.TransferEvent) bool {
		return e.TxHash == h.Hex() && e.LogIndex == logIndex && e.Status == st
	}
}

func lower(a common.Address) domain.Address { return domain.Address(strings.ToLower(a.Hex())) }

// scenario is the common cast: a real chain, a deployed USDC-like token, an
// indexer on it, a funded payer and a recipient key.
type scenario struct {
	t     *testing.T
	d     *devChain
	tk    *token
	ix    *indexer
	payer *ecdsa.PrivateKey
	alice *ecdsa.PrivateKey
	bob   *ecdsa.PrivateKey
}

func newScenario(t *testing.T, m mode) *scenario {
	t.Helper()
	d := newDevChain(t)
	tk := d.deployToken()
	ix := newIndexer(t, d, usdcToken(tk.Addr), m, 3)
	s := &scenario{t: t, d: d, tk: tk, ix: ix, payer: devKeys[1], alice: devKeys[2], bob: devKeys[3]}
	ix.startAndWaitReady()
	// The payer's own funding mint happens after start and must be ignored (nobody watches the payer).
	tk.mint(addrOf(s.payer), usdc(1000))
	return s
}

func (s *scenario) aliceAddr() common.Address { return addrOf(s.alice) }
func (s *scenario) bobAddr() common.Address   { return addrOf(s.bob) }
