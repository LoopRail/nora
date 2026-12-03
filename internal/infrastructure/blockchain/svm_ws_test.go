package blockchain

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go"

	"github.com/LoopRail/nora/internal/domain"
)

// dynamicRegistry is a watched-address set that can change while a listener runs.
type dynamicRegistry struct {
	mu   sync.Mutex
	list []string
}

func (d *dynamicRegistry) set(addrs ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.list = addrs
}
func (d *dynamicRegistry) AddAddress(context.Context, int64, string) error    { return nil }
func (d *dynamicRegistry) RemoveAddress(context.Context, int64, string) error { return nil }
func (d *dynamicRegistry) HasAddress(context.Context, int64, string) (bool, error) {
	return false, nil
}
func (d *dynamicRegistry) ListAddresses(context.Context, int64) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.list...), nil
}

// svmWS speaks Solana's logsSubscribe/logsUnsubscribe protocol.
func svmWS(t *testing.T) *fakeWS {
	var mu sync.Mutex
	next := 100
	return newFakeWS(t, func(c *wsConn, req wsRequest) {
		switch req.Method {
		case "logsSubscribe":
			var filter struct {
				Mentions []string `json:"mentions"`
			}
			_ = json.Unmarshal(req.Params[0], &filter)
			mu.Lock()
			next++
			id := next
			mu.Unlock()
			label := ""
			if len(filter.Mentions) > 0 {
				label = filter.Mentions[0]
			}
			c.addSub(itoa(id), label)
			c.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": id})
		case "logsUnsubscribe":
			c.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": true})
		}
	})
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// notify pushes a logsNotification to whoever subscribed to mention.
func notify(t *testing.T, f *fakeWS, conn int, mention string, sig solana.Signature, slot uint64) {
	t.Helper()
	c := f.conn(conn)
	if c == nil {
		t.Fatalf("no connection %d", conn)
	}
	for id, label := range c.subIDs() {
		if label != mention {
			continue
		}
		var subID int
		_ = json.Unmarshal([]byte(id), &subID)
		c.write(map[string]any{
			"jsonrpc": "2.0", "method": "logsNotification",
			"params": map[string]any{
				"subscription": subID,
				"result": map[string]any{
					"context": map[string]any{"slot": slot},
					"value":   map[string]any{"signature": sig.String(), "err": nil, "logs": []string{}},
				},
			},
		})
		return
	}
	t.Fatalf("nobody subscribed to %s", mention)
}

func fastSVMTimers(t *testing.T) {
	t.Helper()
	fastReconnect(t)
	oldR, oldC := svmReconcileInterval, svmCatchUpInterval
	svmReconcileInterval, svmCatchUpInterval = 20*time.Millisecond, time.Hour
	t.Cleanup(func() { svmReconcileInterval, svmCatchUpInterval = oldR, oldC })
}

func subscribedTo(f *fakeWS) map[string]int {
	out := map[string]int{}
	for _, r := range f.requestsFor("logsSubscribe") {
		var filter struct {
			Mentions []string `json:"mentions"`
		}
		_ = json.Unmarshal(r.Params[0], &filter)
		for _, m := range filter.Mentions {
			out[m]++
		}
	}
	return out
}

func runSVMWS(l *SVMListener, ctx context.Context, url string) chan error {
	done := make(chan error, 1)
	go func() { done <- l.runWS(ctx, url) }()
	return done
}

func TestSVMRunWS_SubscribesPerATAAndDetectsDeposit(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	f.serveSignatures()
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	ws := svmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runSVMWS(f.l, ctx, ws.URL())

	waitFor(t, "subscription", func() bool { return len(subscribedTo(ws)) == 1 })
	subs := subscribedTo(ws)
	if subs[f.ata.String()] != 1 {
		t.Fatalf("subscriptions = %v, want exactly the watched token account (not the mint)", subs)
	}

	notify(t, ws, 0, f.ata.String(), testSig(1), 950)
	waitFor(t, "event", func() bool { return f.pub.count() == 1 })
	if ev := f.pub.first(); ev.Status != domain.Pending || ev.Direction != domain.Incoming || ev.To != domain.Address(f.owner.String()) {
		t.Errorf("event = %+v", ev)
	}

	// The same signature delivered again (WS can repeat) is ignored.
	notify(t, ws, 0, f.ata.String(), testSig(1), 950)
	time.Sleep(100 * time.Millisecond)
	if f.pub.count() != 1 {
		t.Errorf("duplicate notification produced %d events", f.pub.count())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runWS returned %v on shutdown", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWS did not return after cancel")
	}
}

func TestSVMRunWS_ConnectTimeScanRecoversMissedDeposit(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	// The deposit landed while we were disconnected: no WS message will ever
	// arrive for it, only the signature scan can find it.
	f.serveSignatures(sigEntry(testSig(1), 950, "confirmed"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	ws := svmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runSVMWS(f.l, ctx, ws.URL())
	defer func() { cancel(); <-done }()

	waitFor(t, "backfilled event", func() bool { return f.pub.count() == 1 })
	if f.pub.first().BlockNum != 950 {
		t.Errorf("event = %+v", f.pub.first())
	}
}

func TestSVMRunWS_ReconcilesSubscriptionsWithWatchedSet(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	f.serveSignatures()
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, nil })

	mint := solana.MustPublicKeyFromBase58(usdcMint)
	ownerB := solana.NewWallet().PublicKey()
	ataB, _ := getAssociatedTokenAddress(mint, ownerB)

	reg := &dynamicRegistry{}
	reg.set(f.owner.String())
	f.l.watched = reg
	ws := svmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runSVMWS(f.l, ctx, ws.URL())
	defer func() { cancel(); <-done }()

	waitFor(t, "subscription to A", func() bool { return subscribedTo(ws)[f.ata.String()] == 1 })

	reg.set(f.owner.String(), ownerB.String()) // B is added
	waitFor(t, "subscription to B", func() bool { return subscribedTo(ws)[ataB.String()] == 1 })
	if subscribedTo(ws)[f.ata.String()] != 1 {
		t.Error("existing subscription must not be duplicated")
	}

	reg.set(ownerB.String()) // A is removed
	waitFor(t, "unsubscribe A", func() bool { return len(ws.requestsFor("logsUnsubscribe")) == 1 })
}

func TestSVMStart_ReconnectsAndResubscribesAfterDrop(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	f.serveSignatures()
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	ws := svmWS(t)
	status := &fakeStatus{}
	f.l.status = status
	f.l.chain.RPC.WSS = ws.URL()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()

	waitFor(t, "first subscription", func() bool { return subscribedTo(ws)[f.ata.String()] == 1 })
	ws.drop(0)

	waitFor(t, "resubscription", func() bool { return subscribedTo(ws)[f.ata.String()] == 2 })
	if status.errorCount() == 0 {
		t.Error("disconnect was not reported to the status registry")
	}

	notify(t, ws, 1, f.ata.String(), testSig(1), 950)
	waitFor(t, "event after reconnect", func() bool { return f.pub.count() == 1 })

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
}

func TestSVMStart_LoadsPersistedSlotAndFlushesOnShutdown(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	f.l = NewSVMListener(f.l.chain, &fakeRegistry{list: []string{f.owner.String()}}, f.pub, f.store, nil)
	f.store.loaded = 940
	f.serveSignatures()
	ws := svmWS(t)
	f.l.chain.RPC.WSS = ws.URL()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()
	// The connect-time scan moves the cursor from 940 to the head (1000).
	waitFor(t, "cursor advanced", func() bool { return f.l.getLastSlot() == 1000 })
	cancel()
	<-done

	if got := f.store.savedBlock(); got != 1000 {
		t.Errorf("persisted slot = %d, want 1000 (flushed on shutdown)", got)
	}
}

func TestSVMStart_PollModeWithoutWSS(t *testing.T) {
	f := newSVMFixture(t)
	f.l.chain.RPC.WSS = ""
	f.serveSignatures(sigEntry(testSig(1), 950, "confirmed"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()

	// The first scan runs immediately instead of after the 30s idle interval.
	waitFor(t, "poll-mode event", func() bool { return f.pub.count() == 1 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("poll loop did not stop")
	}
}

// With the WebSocket dead, deposits must still be found by scanning over HTTP.
func TestSVMStart_ScansOverHTTPWhileTheWebSocketIsDown(t *testing.T) {
	fastSVMTimers(t)
	f := newSVMFixture(t)
	f.serveSignatures(sigEntry(testSig(1), 950, "confirmed"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	f.l.chain.RPC.WSS = "ws://127.0.0.1:1" // nothing listens here

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()

	waitFor(t, "a deposit found over HTTP", func() bool { return f.pub.count() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
}
