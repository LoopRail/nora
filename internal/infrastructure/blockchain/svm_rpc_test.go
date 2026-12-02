package blockchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/ws"

	"github.com/LoopRail/nora/internal/domain"
)

const usdcMint = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"

// rpcError lets a mock handler choose the JSON-RPC error code.
type rpcError struct {
	code int
	msg  string
}

func (e *rpcError) Error() string { return e.msg }

// mockSolana is a minimal JSON-RPC server. Handlers are looked up by method;
// a handler returning an error yields a JSON-RPC error response.
type mockSolana struct {
	mu       sync.Mutex
	handlers map[string]func(params []json.RawMessage) (any, error)
	calls    map[string]int
	srv      *httptest.Server
}

func newMockSolana(t *testing.T) *mockSolana {
	t.Helper()
	m := &mockSolana{
		handlers: map[string]func([]json.RawMessage) (any, error){},
		calls:    map[string]int{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		m.mu.Lock()
		h := m.handlers[req.Method]
		m.calls[req.Method]++
		m.mu.Unlock()

		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if h == nil {
			resp["error"] = map[string]any{"code": -32601, "message": "method not found: " + req.Method}
		} else if res, err := h(req.Params); err != nil {
			code := -32000
			var re *rpcError
			if errors.As(err, &re) {
				code = re.code
			}
			resp["error"] = map[string]any{"code": code, "message": err.Error()}
		} else {
			resp["result"] = res
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockSolana) handle(method string, h func([]json.RawMessage) (any, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[method] = h
}

func (m *mockSolana) callCount(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[method]
}

func testSig(b byte) solana.Signature {
	var s solana.Signature
	for i := range s {
		s[i] = b
	}
	return s
}

func withCtx(result any) map[string]any {
	return map[string]any{"context": map[string]any{"slot": 1000}, "value": result}
}

// depositTx is a parsed getTransaction response: a transferChecked of 2.5 USDC
// from someone into dstATA.
func depositTx(slot uint64, dstATA string) map[string]any {
	return depositTxAmount(slot, dstATA, "2500000")
}

func depositTxAmount(slot uint64, dstATA, amount string) map[string]any {
	return map[string]any{
		"slot": slot,
		"transaction": map[string]any{
			"signatures": []string{testSig(1).String()},
			"message": map[string]any{
				"accountKeys":     []any{},
				"recentBlockhash": "11111111111111111111111111111111",
				"instructions": []any{map[string]any{
					"program":     "spl-token",
					"programId":   solana.TokenProgramID.String(),
					"stackHeight": nil,
					"parsed": map[string]any{
						"type": "transferChecked",
						"info": map[string]any{
							"source":      "SenderTokenAccount11111111111111111111111111",
							"destination": dstATA,
							"authority":   "SenderWallet111111111111111111111111111111",
							"mint":        usdcMint,
							"tokenAmount": map[string]any{"amount": amount, "decimals": 6},
						},
					},
				}},
			},
		},
		"meta": map[string]any{
			"err": nil, "fee": 5000,
			"preBalances": []any{}, "postBalances": []any{},
			"innerInstructions": []any{}, "logMessages": []any{},
		},
	}
}

type svmFixture struct {
	l     *SVMListener
	mock  *mockSolana
	pub   *fakePub
	store *fakeStore
	owner solana.PublicKey
	ata   solana.PublicKey
}

func newSVMFixture(t *testing.T) *svmFixture {
	t.Helper()
	old := sigFetchDelay
	sigFetchDelay = 0
	t.Cleanup(func() { sigFetchDelay = old })
	mock := newMockSolana(t)
	owner := solana.NewWallet().PublicKey()
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	ata, err := getAssociatedTokenAddress(mint, owner)
	if err != nil {
		t.Fatal(err)
	}

	pub, store := &fakePub{}, &fakeStore{}
	chain := domain.Chain{
		ChainID: 900, Name: "solana-test", NetworkType: domain.SVM,
		RPC:    domain.RPC{HTTP: mock.srv.URL},
		Tokens: []domain.Token{{Symbol: "USDC", Address: usdcMint}},
	}
	reg := &fakeRegistry{list: []string{owner.String()}}
	l := NewSVMListener(chain, reg, pub, store, nil)
	l.setLastSlot(900) // already initialised, so poll scans instead of skipping history

	mock.handle("getSlot", func([]json.RawMessage) (any, error) { return 1000, nil })
	return &svmFixture{l: l, mock: mock, pub: pub, store: store, owner: owner, ata: ata}
}

func (f *svmFixture) serveSignatures(sigs ...map[string]any) {
	f.mock.handle("getSignaturesForAddress", func([]json.RawMessage) (any, error) { return sigs, nil })
}

func sigEntry(sig solana.Signature, slot uint64, status string) map[string]any {
	return map[string]any{"signature": sig.String(), "slot": slot, "err": nil, "memo": nil, "confirmationStatus": status}
}

func TestSVMPoll_DetectsDepositAndAdvancesCursor(t *testing.T) {
	f := newSVMFixture(t)
	f.serveSignatures(sigEntry(testSig(1), 950, "finalized"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })

	hasAddrs, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL))
	if err != nil || !hasAddrs {
		t.Fatalf("poll = %v, %v", hasAddrs, err)
	}

	if len(f.pub.events) != 1 {
		t.Fatalf("published %d events, want 1", len(f.pub.events))
	}
	ev := f.pub.events[0]
	if ev.Direction != domain.Incoming || ev.To != domain.Address(f.owner.String()) ||
		ev.Amount.Int64() != 2500000 || ev.Status != domain.Confirmed || ev.BlockNum != 950 {
		t.Errorf("unexpected event: %+v", ev)
	}
	if len(f.store.pending) != 0 {
		t.Errorf("finalized event must not be saved as pending, got %d", len(f.store.pending))
	}
	if got := f.l.getLastSlot(); got != 1000 {
		t.Errorf("cursor = %d, want 1000", got)
	}

	// A second poll must not re-emit the same transaction.
	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if len(f.pub.events) != 1 {
		t.Errorf("duplicate emission: %d events", len(f.pub.events))
	}
}

func TestSVMPoll_PendingEventIsSavedForConfirmation(t *testing.T) {
	f := newSVMFixture(t)
	f.serveSignatures(sigEntry(testSig(1), 950, "confirmed"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })

	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if len(f.pub.events) != 1 || f.pub.events[0].Status != domain.Pending {
		t.Fatalf("events: %+v", f.pub.events)
	}
	if len(f.store.pending) != 1 {
		t.Errorf("pending saved = %d, want 1", len(f.store.pending))
	}
}

func TestSVMPoll_FailedFetchHoldsCursorAndIsRetried(t *testing.T) {
	f := newSVMFixture(t)
	f.serveSignatures(sigEntry(testSig(1), 950, "finalized"))
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, fmt.Errorf("node unavailable") })

	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if got := f.l.getLastSlot(); got != 900 {
		t.Fatalf("cursor advanced to %d despite failure", got)
	}
	if len(f.pub.events) != 0 {
		t.Fatalf("unexpected events: %+v", f.pub.events)
	}

	// RPC recovers: the next poll picks the transaction up and moves the cursor.
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if len(f.pub.events) != 1 {
		t.Errorf("events after recovery = %d, want 1", len(f.pub.events))
	}
	if got := f.l.getLastSlot(); got != 1000 {
		t.Errorf("cursor = %d, want 1000", got)
	}
}

func TestSVMPoll_SkipsOldAndFailedSignatures(t *testing.T) {
	f := newSVMFixture(t)
	failed := sigEntry(testSig(2), 960, "finalized")
	failed["err"] = map[string]any{"InstructionError": []any{0, "Custom"}}
	f.serveSignatures(sigEntry(testSig(1), 800, "finalized"), failed) // 800 <= cursor, 2 failed on-chain
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })

	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if n := f.mock.callCount("getTransaction"); n != 0 {
		t.Errorf("fetched %d transactions, want 0", n)
	}
}

func TestSVMPoll_InitialisesCursorWithoutBackfill(t *testing.T) {
	f := newSVMFixture(t)
	f.l = NewSVMListener(f.l.chain, &fakeRegistry{list: []string{f.owner.String()}}, f.pub, f.store, nil)
	f.serveSignatures()

	if _, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL)); err != nil {
		t.Fatal(err)
	}
	if got := f.l.getLastSlot(); got != 1000 {
		t.Errorf("cursor = %d, want head 1000", got)
	}
	if f.store.saved != 1000 {
		t.Errorf("persisted cursor = %d, want 1000", f.store.saved)
	}
}

func TestSVMPoll_NoWatchedAddresses(t *testing.T) {
	f := newSVMFixture(t)
	f.l.watched = &fakeRegistry{}

	hasAddrs, err := f.l.poll(context.Background(), rpc.New(f.mock.srv.URL))
	if err != nil || hasAddrs {
		t.Errorf("poll = %v, %v; want false, nil", hasAddrs, err)
	}
	if n := f.mock.callCount("getSignaturesForAddress"); n != 0 {
		t.Errorf("scanned signatures with nothing watched")
	}
}

func TestSVMPoll_PagesUntilCursor(t *testing.T) {
	f := newSVMFixture(t)
	page := 0
	f.mock.handle("getSignaturesForAddress", func([]json.RawMessage) (any, error) {
		page++
		out := make([]map[string]any, 0, sigPageSize)
		for i := 0; i < sigPageSize; i++ {
			// All newer than the cursor on page one, reaching it on page two.
			slot := uint64(1990 - page*10)
			if page == 2 && i == sigPageSize-1 {
				slot = 800
			}
			out = append(out, sigEntry(testSig(byte(page*100+i%100+1)), slot, "finalized"))
		}
		return out, nil
	})
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, nil })

	_, _, _, err := f.l.pollATA(context.Background(), rpc.New(f.mock.srv.URL), f.ata, solana.MustPublicKeyFromBase58(usdcMint), map[string]string{f.ata.String(): f.owner.String()}, 900)
	if err != nil {
		t.Fatal(err)
	}
	if page != 2 {
		t.Errorf("fetched %d pages, want 2", page)
	}
}

func wsLog(t *testing.T, sig solana.Signature, slot uint64) *ws.LogResult {
	t.Helper()
	raw := fmt.Sprintf(`{"context":{"slot":%d},"value":{"signature":%q,"err":null,"logs":[]}}`, slot, sig.String())
	var res ws.LogResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatal(err)
	}
	return &res
}

func TestSVMHandleWSLog_FailureIsRetriedLater(t *testing.T) {
	f := newSVMFixture(t)
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	atas := map[string]string{f.ata.String(): f.owner.String()}
	client := rpc.New(f.mock.srv.URL)
	sig := testSig(1)

	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, fmt.Errorf("not yet indexed") })
	f.l.handleWSLog(context.Background(), client, wsLog(t, sig, 950), mint, atas)

	if len(f.pub.events) != 0 || f.l.hasSeen(sig.String()) {
		t.Fatal("failed fetch must not emit or mark seen")
	}
	if n := f.l.retryFailed(context.Background(), client, mint, atas); n != 1 {
		t.Fatalf("outstanding after failed retry = %d, want 1", n)
	}

	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })
	if n := f.l.retryFailed(context.Background(), client, mint, atas); n != 0 {
		t.Fatalf("outstanding after successful retry = %d, want 0", n)
	}
	if len(f.pub.events) != 1 || f.pub.events[0].Status != domain.Pending {
		t.Errorf("events: %+v", f.pub.events)
	}
	if len(f.store.pending) != 1 {
		t.Errorf("pending saved = %d", len(f.store.pending))
	}
}

func TestSVMHandleWSLog_DuplicateIgnored(t *testing.T) {
	f := newSVMFixture(t)
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	atas := map[string]string{f.ata.String(): f.owner.String()}
	client := rpc.New(f.mock.srv.URL)
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return depositTx(950, f.ata.String()), nil })

	for i := 0; i < 3; i++ {
		f.l.handleWSLog(context.Background(), client, wsLog(t, testSig(1), 950), mint, atas)
	}
	if len(f.pub.events) != 1 {
		t.Errorf("events = %d, want 1", len(f.pub.events))
	}
	if n := f.mock.callCount("getTransaction"); n != 1 {
		t.Errorf("fetched %d times, want 1", n)
	}
}

func TestSVMRetryFailed_GivesUpAfterMaxAttempts(t *testing.T) {
	f := newSVMFixture(t)
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	atas := map[string]string{f.ata.String(): f.owner.String()}
	client := rpc.New(f.mock.srv.URL)
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, fmt.Errorf("gone") })

	f.l.recordFailure(testSig(1), 950)
	var left int
	for i := 0; i < maxRetryAttempts; i++ {
		left = f.l.retryFailed(context.Background(), client, mint, atas)
	}
	if left != 0 {
		t.Errorf("entry not dropped after %d attempts (left=%d)", maxRetryAttempts, left)
	}
}

func TestSVMWatchedATAs_SkipsInvalidAddresses(t *testing.T) {
	f := newSVMFixture(t)
	f.l.watched = &fakeRegistry{list: []string{f.owner.String(), "not-a-valid-address"}}

	atas, err := f.l.watchedATAs(context.Background(), solana.MustPublicKeyFromBase58(usdcMint))
	if err != nil {
		t.Fatal(err)
	}
	if len(atas) != 1 || atas[f.ata.String()] != f.owner.String() {
		t.Errorf("atas = %v", atas)
	}
}

func TestSVMFetchParsed_DoesNotRetryOtherErrors(t *testing.T) {
	f := newSVMFixture(t)
	n := 0
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) {
		n++
		return nil, fmt.Errorf("boom") // non-429 errors are not retried
	})
	if _, err := f.l.fetchParsed(context.Background(), rpc.New(f.mock.srv.URL), testSig(1)); err == nil {
		t.Fatal("expected error")
	}
	if n != 1 {
		t.Errorf("non-rate-limit error attempted %d times, want 1", n)
	}
}

func fastRetry(t *testing.T) {
	t.Helper()
	old := rpcRetryBackoff
	rpcRetryBackoff = time.Millisecond
	t.Cleanup(func() { rpcRetryBackoff = old })
}

func TestSVMFetchParsed_RetriesRateLimitThenSucceeds(t *testing.T) {
	fastRetry(t)
	f := newSVMFixture(t)
	var calls int
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) {
		calls++
		if calls < 3 {
			return nil, &rpcError{code: 429, msg: "too many requests"}
		}
		return depositTx(950, f.ata.String()), nil
	})

	parsed, err := f.l.fetchParsed(context.Background(), rpc.New(f.mock.srv.URL), testSig(1))
	if err != nil || parsed == nil {
		t.Fatalf("fetchParsed = %v, %v", parsed, err)
	}
	if calls != 3 {
		t.Errorf("attempts = %d, want 3", calls)
	}
}

func TestSVMFetchParsed_GivesUpAfterThreeRateLimits(t *testing.T) {
	fastRetry(t)
	f := newSVMFixture(t)
	var calls int
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) {
		calls++
		return nil, &rpcError{code: 429, msg: "too many requests"}
	})

	if _, err := f.l.fetchParsed(context.Background(), rpc.New(f.mock.srv.URL), testSig(1)); err == nil {
		t.Fatal("expected an error after exhausting retries")
	}
	if calls != 3 {
		t.Errorf("attempts = %d, want 3", calls)
	}
}

func TestSVMFetchParsed_StopsRetryingWhenContextCancelled(t *testing.T) {
	old := rpcRetryBackoff
	rpcRetryBackoff = time.Hour
	defer func() { rpcRetryBackoff = old }()

	f := newSVMFixture(t)
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) {
		return nil, &rpcError{code: 429, msg: "slow down"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := f.l.fetchParsed(ctx, rpc.New(f.mock.srv.URL), testSig(1)); err == nil {
		t.Fatal("expected error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("backoff sleep ignored context cancellation")
	}
}

func TestIsRateLimited(t *testing.T) {
	if isRateLimited(errors.New("plain")) {
		t.Error("plain error is not a rate limit")
	}
	f := newSVMFixture(t)
	f.mock.handle("getTransaction", func([]json.RawMessage) (any, error) { return nil, &rpcError{code: 429, msg: "x"} })
	_, err := rpc.New(f.mock.srv.URL).GetParsedTransaction(context.Background(), testSig(1), nil)
	if !isRateLimited(err) {
		t.Errorf("429 JSON-RPC error not recognised: %v", err)
	}
	// wrapped errors must still be recognised
	if !isRateLimited(fmt.Errorf("wrapped: %w", err)) {
		t.Error("wrapped 429 not recognised")
	}
}
