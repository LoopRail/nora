package application

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
)

type memStore struct {
	mu      sync.Mutex
	pending map[string]domain.TransferEvent
	deleted []string
	loadErr error
}

func newMemStore(evs ...domain.TransferEvent) *memStore {
	m := &memStore{pending: map[string]domain.TransferEvent{}}
	for _, e := range evs {
		m.pending[key(e.TxHash, e.LogIndex)] = e
	}
	return m
}

func key(tx string, idx uint) string { return tx + ":" + string(rune('0'+idx)) }

func (m *memStore) LoadLastBlock(context.Context, int64) (uint64, error)           { return 0, nil }
func (m *memStore) SaveLastBlock(context.Context, int64, uint64) error             { return nil }
func (m *memStore) SavePending(context.Context, int64, domain.TransferEvent) error { return nil }
func (m *memStore) LoadPending(context.Context, int64) ([]domain.TransferEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	out := make([]domain.TransferEvent, 0, len(m.pending))
	for _, e := range m.pending {
		out = append(out, e)
	}
	return out, nil
}
func (m *memStore) DeletePending(_ context.Context, _ int64, tx string, idx uint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.pending, key(tx, idx))
	m.deleted = append(m.deleted, tx)
	return nil
}
func (m *memStore) Stats(context.Context) (int64, int64, error)  { return 0, 0, nil }
func (m *memStore) ClearChainState(context.Context, int64) error { return nil }

func (m *memStore) pendingCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

type recPub struct {
	mu     sync.Mutex
	events []domain.TransferEvent
	err    error
}

func (p *recPub) Publish(_ context.Context, e domain.TransferEvent) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.events = append(p.events, e)
	return nil
}

// jsonRPCServer answers JSON-RPC calls from a method -> result map.
func jsonRPCServer(t *testing.T, results map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if res, ok := results[req.Method]; ok {
			resp["result"] = res
		} else {
			resp["error"] = map[string]any{"code": -32601, "message": "unsupported " + req.Method}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// statusEchoServer answers getSignatureStatuses with one entry per requested
// signature, looked up in byTx (missing => null, i.e. unknown to the cluster).
func statusEchoServer(t *testing.T, byTx map[string]any) *httptest.Server {
	calls := 0
	return statusEchoServerCounting(t, byTx, &calls)
}

func statusEchoServerCounting(t *testing.T, byTx map[string]any, calls *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		*calls++

		var sigs []string
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params[0], &sigs)
		}
		values := make([]any, len(sigs))
		for i, sig := range sigs {
			values[i] = byTx[sig]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"context": map[string]any{"slot": 1}, "value": values},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}
