package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
)

type getLogsCall struct{ from, to string }

// evmMock serves eth_blockNumber and eth_getLogs.
type evmMock struct {
	mu     sync.Mutex
	calls  []getLogsCall
	logs   func(call getLogsCall) ([]any, error)
	client *ethclient.Client
	url    string
}

func newEVMMock(t *testing.T, head uint64, logs func(getLogsCall) ([]any, error)) *evmMock {
	t.Helper()
	m := &evmMock{logs: logs}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}

		switch req.Method {
		case "eth_blockNumber":
			resp["result"] = fmt.Sprintf("0x%x", head)
		case "eth_getLogs":
			var f struct {
				FromBlock string `json:"fromBlock"`
				ToBlock   string `json:"toBlock"`
			}
			_ = json.Unmarshal(req.Params[0], &f)
			call := getLogsCall{f.FromBlock, f.ToBlock}
			m.mu.Lock()
			m.calls = append(m.calls, call)
			m.mu.Unlock()
			res, err := m.logs(call)
			if err != nil {
				resp["error"] = map[string]any{"code": -32000, "message": err.Error()}
			} else {
				resp["result"] = res
			}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "unsupported"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)

	c, err := ethclient.Dial(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	m.client = c
	m.url = srv.URL
	return m
}

func (m *evmMock) getLogsCalls() []getLogsCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]getLogsCall(nil), m.calls...)
}

func rpcLog(token string, from, to string, block uint64, idx int) map[string]any {
	return map[string]any{
		"address":          token,
		"topics":           []string{transferTopic.Hex(), common.HexToHash(from).Hex(), common.HexToHash(to).Hex()},
		"data":             "0x" + fmt.Sprintf("%064x", 1_000_000),
		"blockNumber":      fmt.Sprintf("0x%x", block),
		"transactionHash":  common.HexToHash("0xabc").Hex(),
		"transactionIndex": "0x0",
		"blockHash":        common.HexToHash(fmt.Sprintf("0x%x", block)).Hex(),
		"logIndex":         fmt.Sprintf("0x%x", idx),
		"removed":          false,
	}
}

func TestEVMFillGap_ProcessesLogsAndAdvancesCursor(t *testing.T) {
	l, st, pub := newTestEVM(&fakeRegistry{addrs: map[string]bool{watched: true}})
	m := newEVMMock(t, 150, func(getLogsCall) ([]any, error) {
		return []any{rpcLog(usdc, other, watched, 120, 0)}, nil
	})

	if err := l.fillGap(context.Background(), m.client, 101, 150); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 1 || pub.events[0].Direction != domain.Incoming {
		t.Fatalf("events: %+v", pub.events)
	}
	if len(st.pending) != 1 {
		t.Errorf("pending = %d", len(st.pending))
	}
	if got := l.getLastBlock(); got != 150 {
		t.Errorf("cursor = %d, want 150", got)
	}
}

func TestEVMFillGap_ChunksLargeRanges(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	m := newEVMMock(t, 0, func(getLogsCall) ([]any, error) { return []any{}, nil })

	// 5001 blocks => chunks of evmMaxBlockRange+1 = 2001 blocks: 3 requests.
	if err := l.fillGap(context.Background(), m.client, 1, 5001); err != nil {
		t.Fatal(err)
	}
	calls := m.getLogsCalls()
	if len(calls) != 3 {
		t.Fatalf("getLogs calls = %v, want 3", calls)
	}
	want := []getLogsCall{{"0x1", "0x7d1"}, {"0x7d2", "0xfa2"}, {"0xfa3", "0x1389"}}
	for i, c := range calls {
		if c != want[i] {
			t.Errorf("call %d = %v, want %v", i, c, want[i])
		}
	}
	if got := l.getLastBlock(); got != 5001 {
		t.Errorf("cursor = %d, want 5001", got)
	}
}

func TestEVMFillGap_LookupErrorStopsWithoutAdvancing(t *testing.T) {
	l, _, pub := newTestEVM(&fakeRegistry{err: fmt.Errorf("redis down")})
	m := newEVMMock(t, 0, func(getLogsCall) ([]any, error) {
		return []any{rpcLog(usdc, other, watched, 120, 0)}, nil
	})

	if err := l.fillGap(context.Background(), m.client, 101, 150); err == nil {
		t.Fatal("expected error")
	}
	if l.getLastBlock() != 0 || len(pub.events) != 0 {
		t.Errorf("cursor=%d events=%d; nothing should have advanced", l.getLastBlock(), len(pub.events))
	}
}

func TestEVMFillGap_ArchiveLimitSkipsToHead(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	m := newEVMMock(t, 0, func(getLogsCall) ([]any, error) { return nil, fmt.Errorf("403 Forbidden: archive") })

	if err := l.fillGap(context.Background(), m.client, 1, 9000); err != nil {
		t.Fatalf("archive limit should be tolerated, got %v", err)
	}
	if got := l.getLastBlock(); got != 9000 {
		t.Errorf("cursor = %d, want 9000", got)
	}
}

func TestEVMFillGap_OtherRPCErrorsPropagate(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	m := newEVMMock(t, 0, func(getLogsCall) ([]any, error) { return nil, fmt.Errorf("internal error") })

	if err := l.fillGap(context.Background(), m.client, 1, 10); err == nil {
		t.Fatal("expected error")
	}
	if l.getLastBlock() != 0 {
		t.Error("cursor advanced despite failure")
	}
}

func TestEVMGapFillTick_CatchesUpToHead(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	l.setLastBlock(95)
	m := newEVMMock(t, 100, func(getLogsCall) ([]any, error) { return []any{}, nil })

	l.gapFillTick(context.Background(), m.client)
	if got := l.getLastBlock(); got != 100 {
		t.Errorf("cursor = %d, want 100", got)
	}
	if calls := m.getLogsCalls(); len(calls) != 1 || calls[0].from != "0x60" {
		t.Errorf("calls = %v", calls)
	}

	// Already at head: no further requests.
	l.gapFillTick(context.Background(), m.client)
	if len(m.getLogsCalls()) != 1 {
		t.Error("tick at head should not query logs")
	}
}

func TestEVMFillGap_CancelledContextStops(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	m := newEVMMock(t, 0, func(getLogsCall) ([]any, error) { return []any{}, nil })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.fillGap(ctx, m.client, 1, 100); err == nil {
		t.Error("expected context error")
	}
	if len(m.getLogsCalls()) != 0 {
		t.Error("made RPC calls after cancel")
	}
}

// Without a persisted cursor a poll-mode listener must start at head instead of
// scanning the chain's entire history.
func TestEVMGapFillTick_FreshListenerStartsAtHeadWithoutBackfill(t *testing.T) {
	l, st, _ := newTestEVM(&fakeRegistry{})
	m := newEVMMock(t, 20_000_000, func(getLogsCall) ([]any, error) { return []any{}, nil })

	l.gapFillTick(context.Background(), m.client)

	if got := l.getLastBlock(); got != 20_000_000 {
		t.Errorf("cursor = %d, want head", got)
	}
	if st.savedBlock() != 20_000_000 {
		t.Errorf("persisted = %d", st.savedBlock())
	}
	if n := len(m.getLogsCalls()); n != 0 {
		t.Errorf("backfilled %d chunks from genesis", n)
	}
}

// When the cursor is already at the head (live logs keep it there), a tick has
// nothing to scan but must still report the current head to the dashboard.
func TestEVMGapFillTick_ReportsTheHeadEvenWhenCaughtUp(t *testing.T) {
	l, _, _ := newTestEVM(&fakeRegistry{})
	status := &fakeStatus{}
	l.status = status
	l.setLastBlock(100)
	m := newEVMMock(t, 100, func(getLogsCall) ([]any, error) { return []any{}, nil })

	l.gapFillTick(context.Background(), m.client)
	if got, ok := status.lastScan(); !ok || got.head != 100 || got.last != 100 {
		t.Errorf("status after a caught-up tick = %+v (reported=%v), want head 100 / indexed 100", got, ok)
	}

	// The chain moves on and live logs have not advanced the cursor: the status must follow.
	m2 := newEVMMock(t, 130, func(getLogsCall) ([]any, error) { return []any{}, nil })
	l.gapFillTick(context.Background(), m2.client)
	if got, _ := status.lastScan(); got.head != 130 || got.last != 130 {
		t.Errorf("status after catching up = %+v, want 130/130", got)
	}
}
