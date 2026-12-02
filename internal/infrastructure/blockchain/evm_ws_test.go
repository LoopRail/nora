package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
)

// evmWS answers eth_subscribe/eth_unsubscribe and lets tests push log
// notifications to the subscriber.
func evmWS(t *testing.T) *fakeWS {
	var n int
	var mu sync.Mutex
	return newFakeWS(t, func(c *wsConn, req wsRequest) {
		switch req.Method {
		case "eth_subscribe":
			mu.Lock()
			n++
			id := fmt.Sprintf("0xsub%d", n)
			mu.Unlock()
			c.addSub(id, "logs")
			c.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": id})
		case "eth_unsubscribe":
			c.write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": true})
		}
	})
}

func pushLog(f *fakeWS, conn int, log map[string]any) {
	c := f.conn(conn)
	for id := range c.subIDs() {
		c.write(map[string]any{
			"jsonrpc": "2.0", "method": "eth_subscription",
			"params": map[string]any{"subscription": id, "result": log},
		})
	}
}

type scanCall struct{ head, last uint64 }

type fakeStatus struct {
	mu     sync.Mutex
	errors []string
	scans  []scanCall
}

func (f *fakeStatus) SetRunning(int64) {}
func (f *fakeStatus) SetScanning(_ int64, head, last uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scans = append(f.scans, scanCall{head, last})
}
func (f *fakeStatus) lastScan() (scanCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.scans) == 0 {
		return scanCall{}, false
	}
	return f.scans[len(f.scans)-1], true
}
func (f *fakeStatus) SetError(_ int64, e string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errors = append(f.errors, e)
}
func (f *fakeStatus) errorCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.errors)
}

func runWSAsync(l *EVMListener, ctx context.Context, c *ethclient.Client, url string) chan error {
	done := make(chan error, 1)
	go func() { done <- l.runWS(ctx, c, url) }()
	return done
}

func TestEVMRunWS_DeliversLiveLogsAndFlushesOnShutdown(t *testing.T) {
	l, st, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	http := newEVMMock(t, 100, func(getLogsCall) ([]any, error) { return []any{}, nil })
	ws := evmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runWSAsync(l, ctx, http.client, ws.URL())

	waitFor(t, "eth_subscribe", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })

	// The subscription must be restricted to our token and the Transfer topic.
	var filter struct {
		Address []string `json:"address"`
		Topics  [][]string
	}
	req := ws.requestsFor("eth_subscribe")[0]
	if err := json.Unmarshal(req.Params[1], &filter); err != nil {
		t.Fatal(err)
	}
	if len(filter.Address) != 1 || !strings.EqualFold(filter.Address[0], usdc) {
		t.Errorf("subscription addresses = %v, want only %s", filter.Address, usdc)
	}
	if len(filter.Topics) == 0 || !strings.EqualFold(filter.Topics[0][0], transferTopic.Hex()) {
		t.Errorf("subscription topics = %v", filter.Topics)
	}

	pushLog(ws, 0, rpcLog(usdc, other, watched, 101, 0))
	waitFor(t, "published event", func() bool { return pub.count() == 1 })
	if pub.first().BlockNum != 101 || st.pendingCount() != 1 {
		t.Errorf("event=%+v pending=%d", pub.first(), st.pendingCount())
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
	if st.savedBlock() != 101 {
		t.Errorf("persisted cursor = %d, want 101 (shutdown flush)", st.savedBlock())
	}
}

func TestEVMRunWS_InitialisesCursorAtHead(t *testing.T) {
	l, st, _ := newTestEVM(&fakeRegistry{})
	http := newEVMMock(t, 500, func(getLogsCall) ([]any, error) { return []any{}, nil })
	ws := evmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runWSAsync(l, ctx, http.client, ws.URL())
	waitFor(t, "subscription", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })
	cancel()
	<-done

	if l.getLastBlock() != 500 || st.savedBlock() != 500 {
		t.Errorf("cursor=%d persisted=%d, want 500", l.getLastBlock(), st.savedBlock())
	}
	if n := len(http.getLogsCalls()); n != 0 {
		t.Errorf("fresh listener must not backfill history, made %d getLogs calls", n)
	}
}

func TestEVMRunWS_CatchesUpGapBeforeSubscribing(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	l.setLastBlock(90)
	http := newEVMMock(t, 100, func(getLogsCall) ([]any, error) {
		return []any{rpcLog(usdc, other, watched, 95, 0)}, nil
	})
	ws := evmWS(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := runWSAsync(l, ctx, http.client, ws.URL())
	waitFor(t, "subscription", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })
	cancel()
	<-done

	calls := http.getLogsCalls()
	if len(calls) != 1 || calls[0].from != "0x5b" || calls[0].to != "0x64" {
		t.Errorf("getLogs calls = %v, want 91..100", calls)
	}
	if pub.count() != 1 || pub.first().BlockNum != 95 {
		t.Errorf("gap event not delivered: %d events", pub.count())
	}
}

func TestEVMRunWS_LogHandlingErrorRewindsAndReconnects(t *testing.T) {
	reg := &fakeRegistry{err: fmt.Errorf("redis down")}
	l, _, _ := newTestEVM(reg)
	l.setLastBlock(100)
	http := newEVMMock(t, 100, func(getLogsCall) ([]any, error) { return []any{}, nil })
	ws := evmWS(t)

	done := runWSAsync(l, context.Background(), http.client, ws.URL())
	waitFor(t, "subscription", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })
	pushLog(ws, 0, rpcLog(usdc, other, watched, 100, 0))

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error so the caller reconnects")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runWS kept running after a log could not be evaluated")
	}
	if got := l.getLastBlock(); got != 99 {
		t.Errorf("cursor = %d, want rewound to 99 so the log is re-scanned", got)
	}
}

func TestEVMStart_ReconnectsAfterDroppedConnection(t *testing.T) {
	fastReconnect(t)
	reg := &fakeRegistry{addrs: map[string]bool{watched: true}}
	l, _, pub := newTestEVM(reg)
	status := &fakeStatus{}
	l.status = status

	http := newEVMMock(t, 100, func(getLogsCall) ([]any, error) { return []any{}, nil })
	ws := evmWS(t)
	l.chain.RPC.HTTP = http.url
	l.chain.RPC.WSS = ws.URL()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Start(ctx) }()

	waitFor(t, "first subscription", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })
	ws.drop(0)

	waitFor(t, "resubscription on a new connection", func() bool { return len(ws.requestsFor("eth_subscribe")) == 2 })
	if status.errorCount() == 0 {
		t.Error("disconnect was not reported to the status registry")
	}

	pushLog(ws, 1, rpcLog(usdc, other, watched, 101, 0))
	waitFor(t, "event after reconnect", func() bool { return pub.count() == 1 })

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

func TestEVMStart_LoadsPersistedCursor(t *testing.T) {
	fastReconnect(t)
	l, st, _ := newTestEVM(&fakeRegistry{})
	st.loaded = 77
	http := newEVMMock(t, 77, func(getLogsCall) ([]any, error) { return []any{}, nil })
	ws := evmWS(t)
	l.chain.RPC.HTTP, l.chain.RPC.WSS = http.url, ws.URL()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Start(ctx) }()
	waitFor(t, "subscription", func() bool { return len(ws.requestsFor("eth_subscribe")) == 1 })
	cancel()
	<-done

	if len(http.getLogsCalls()) != 0 {
		t.Error("cursor equal to head should not trigger a backfill")
	}
	if l.getLastBlock() != 77 {
		t.Errorf("cursor = %d, want 77", l.getLastBlock())
	}
}

var _ = domain.Incoming
