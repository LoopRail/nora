package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

const stellarIssuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"

func acct(n byte) string {
	key := make([]byte, 32)
	key[0] = n
	return domain.EncodeStellarAccount(key)
}

func toid(ledger, tx, op uint64) uint64 { return ledger<<32 | tx<<12 | op }

// mockHorizon serves /ledgers and /accounts/{id}/payments with Horizon's
// cursor/limit/order semantics.
type mockHorizon struct {
	srv *httptest.Server

	mu       sync.Mutex
	head     uint64
	ops      map[string][]map[string]any // account -> operations
	failures map[string]int              // account -> HTTP status to return
	requests []string
}

func newMockHorizon(t *testing.T) *mockHorizon {
	t.Helper()
	m := &mockHorizon{head: 1000, ops: map[string][]map[string]any{}, failures: map[string]int{}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.requests = append(m.requests, r.URL.RequestURI())

		switch {
		case r.URL.Path == "/ledgers":
			writeJSON(w, map[string]any{"_embedded": map[string]any{"records": []any{map[string]any{"sequence": m.head}}}})
		case strings.HasPrefix(r.URL.Path, "/accounts/") && strings.HasSuffix(r.URL.Path, "/payments"):
			account := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/accounts/"), "/payments")
			if code := m.failures[account]; code != 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"title":"failure"}`))
				return
			}
			cursor, _ := strconv.ParseUint(r.URL.Query().Get("cursor"), 10, 64)
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			var page []map[string]any
			for _, op := range m.ops[account] {
				id, _ := strconv.ParseUint(op["paging_token"].(string), 10, 64)
				if id > cursor {
					page = append(page, op)
				}
			}
			sort.Slice(page, func(i, j int) bool { return page[i]["paging_token"].(string) < page[j]["paging_token"].(string) })
			if limit > 0 && len(page) > limit {
				page = page[:limit]
			}
			writeJSON(w, map[string]any{"_embedded": map[string]any{"records": page}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (m *mockHorizon) add(account string, op map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops[account] = append(m.ops[account], op)
}

func (m *mockHorizon) requestCount(substr string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.requests {
		if strings.Contains(r, substr) {
			n++
		}
	}
	return n
}

func (m *mockHorizon) setFailure(account string, status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if status == 0 {
		delete(m.failures, account)
	} else {
		m.failures[account] = status
	}
}

// payment builds a Horizon payment operation (with the joined transaction).
func payment(id uint64, from, to, amount string, mods ...func(map[string]any)) map[string]any {
	op := map[string]any{
		"paging_token": strconv.FormatUint(id, 10), "id": strconv.FormatUint(id, 10),
		"type": "payment", "transaction_successful": true,
		"transaction_hash": fmt.Sprintf("hash%d", id),
		"created_at":       "2026-11-23T20:00:00Z",
		"asset_type":       "credit_alphanum4", "asset_code": "USDC", "asset_issuer": stellarIssuer,
		"from": from, "to": to, "amount": amount,
		"transaction": map[string]any{"successful": true, "ledger": id >> 32, "memo_type": "none"},
	}
	for _, m := range mods {
		m(op)
	}
	return op
}

func withMemo(typ, memo string) func(map[string]any) {
	return func(op map[string]any) {
		op["transaction"].(map[string]any)["memo_type"] = typ
		op["transaction"].(map[string]any)["memo"] = memo
	}
}

type stellarFixture struct {
	l             *StellarListener
	h             *mockHorizon
	pub           *fakePub
	store         *fakeStore
	deposit, user string
}

func newStellarFixture(t *testing.T) *stellarFixture {
	t.Helper()
	h := newMockHorizon(t)
	pub, store := &fakePub{}, &fakeStore{}
	deposit := acct(1)
	chain := config.ChainConfig{
		ChainID: 800000100, Name: "stellar-test", NetworkType: domain.Stellar,
		RPC:    config.RPC{HTTP: h.srv.URL},
		Tokens: []domain.Token{{Symbol: "USDC", Address: stellarIssuer, Decimals: 7}},
	}
	l := NewStellarListener(chain, &fakeRegistry{list: []string{deposit}}, pub, store, nil, false)
	l.setCursor(ledgerEnd(900)) // initialised: history before ledger 901 is ignored
	return &stellarFixture{l: l, h: h, pub: pub, store: store, deposit: deposit, user: acct(2)}
}

func (f *stellarFixture) poll(t *testing.T) {
	t.Helper()
	if err := f.l.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStellarPoll_IncomingPaymentWithTextMemo(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit, payment(toid(950, 3, 2), f.user, f.deposit, "12.3400000", withMemo("text", "user-42")))

	f.poll(t)

	if f.pub.count() != 1 {
		t.Fatalf("events = %d, want 1", f.pub.count())
	}
	ev := f.pub.first()
	if ev.Direction != domain.Incoming || ev.Status != domain.Confirmed ||
		ev.Memo != "user-42" || ev.Amount.Int64() != 123_400_000 ||
		ev.To != domain.Address(f.deposit) || ev.From != domain.Address(f.user) ||
		ev.Token != stellarIssuer || ev.BlockNum != 950 || ev.LogIndex != 2 ||
		ev.TxHash != fmt.Sprintf("hash%d", toid(950, 3, 2)) || ev.ChainID != 800000100 {
		t.Errorf("event = %+v", ev)
	}
	if ev.Timestamp.Year() != 2026 {
		t.Errorf("timestamp not taken from the ledger close time: %v", ev.Timestamp)
	}
	if f.store.pendingCount() != 0 {
		t.Error("final ledgers must not be stored as pending")
	}
}

func TestStellarPoll_MuxedDestinationRoutesByMuxedID(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000", func(op map[string]any) {
		op["to_muxed"] = "M...irrelevant"
		op["to_muxed_id"] = "9007199254740993" // > 2^53: must stay a string
	}))

	f.poll(t)

	if f.pub.count() != 1 {
		t.Fatalf("events = %d", f.pub.count())
	}
	if ev := f.pub.first(); ev.Memo != "9007199254740993" || ev.To != domain.Address(f.deposit) {
		t.Errorf("event = %+v", ev)
	}
}

func TestStellarPoll_NumericMuxedIDIsAlsoAccepted(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000", func(op map[string]any) { op["to_muxed_id"] = 77 }))
	f.poll(t)
	if f.pub.count() != 1 || f.pub.first().Memo != "77" {
		t.Errorf("events = %d, memo = %q", f.pub.count(), f.pub.first().Memo)
	}
}

func TestStellarPoll_IdMemoAndNoMemo(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit,
		payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000", withMemo("id", "123456")),
	)
	f.h.add(f.deposit, payment(toid(951, 1, 1), f.user, f.deposit, "2.0000000")) // memo_type none
	f.poll(t)

	if f.pub.count() != 2 {
		t.Fatalf("events = %d", f.pub.count())
	}
	f.pub.mu.Lock()
	defer f.pub.mu.Unlock()
	if f.pub.events[0].Memo != "123456" || f.pub.events[1].Memo != "" {
		t.Errorf("memos = %q, %q", f.pub.events[0].Memo, f.pub.events[1].Memo)
	}
}

func TestStellarPoll_OutgoingPayment(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.deposit, f.user, "5.0000000"))
	f.poll(t)

	if f.pub.count() != 1 || f.pub.first().Direction != domain.Outgoing {
		t.Errorf("events = %d, first = %+v", f.pub.count(), f.pub.first())
	}
}

func TestStellarPoll_PathPaymentsCount(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit,
		payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000", func(op map[string]any) { op["type"] = "path_payment_strict_receive" }),
	)
	f.h.add(f.deposit, payment(toid(951, 1, 1), f.user, f.deposit, "2.0000000", func(op map[string]any) { op["type"] = "path_payment_strict_send" }))
	f.poll(t)
	if f.pub.count() != 2 {
		t.Errorf("events = %d, want 2", f.pub.count())
	}
}

func TestStellarPoll_IgnoresSpoofedOtherAssetsFailuresAndOtherOps(t *testing.T) {
	f := newStellarFixture(t)
	spoofIssuer := acct(9)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "100.0000000", func(op map[string]any) { op["asset_issuer"] = spoofIssuer })) // same code, wrong issuer
	f.h.add(f.deposit, payment(toid(951, 1, 1), f.user, f.deposit, "100.0000000", func(op map[string]any) { op["asset_code"] = "EURC" }))
	f.h.add(f.deposit, payment(toid(952, 1, 1), f.user, f.deposit, "100.0000000", func(op map[string]any) {
		op["asset_type"] = "native"
		delete(op, "asset_code")
		delete(op, "asset_issuer")
	}))
	f.h.add(f.deposit, payment(toid(953, 1, 1), f.user, f.deposit, "100.0000000", func(op map[string]any) {
		op["transaction_successful"] = false
		op["transaction"].(map[string]any)["successful"] = false
	}))
	f.h.add(f.deposit, payment(toid(954, 1, 1), f.user, f.deposit, "100.0000000", func(op map[string]any) { op["type"] = "create_account" }))
	f.h.add(f.deposit, payment(toid(955, 1, 1), f.user, f.deposit, "0.0000000"))  // zero amount
	f.h.add(f.deposit, payment(toid(956, 1, 1), acct(7), acct(8), "100.0000000")) // neither side watched

	f.poll(t)
	if f.pub.count() != 0 {
		t.Errorf("events = %d, want 0 (%+v)", f.pub.count(), f.pub.first())
	}
}

func TestStellarPoll_PaginatesThroughManyPayments(t *testing.T) {
	old := stellarPageSize
	stellarPageSize = 2
	defer func() { stellarPageSize = old }()

	f := newStellarFixture(t)
	for i := uint64(0); i < 5; i++ {
		f.h.add(f.deposit, payment(toid(950+i, 1, 1), f.user, f.deposit, "1.0000000"))
	}
	f.poll(t)

	if f.pub.count() != 5 {
		t.Errorf("events = %d, want 5", f.pub.count())
	}
	if n := f.h.requestCount("/payments"); n != 3 { // 2 + 2 + 1
		t.Errorf("payment page requests = %d, want 3", n)
	}
}

func TestStellarPoll_AdvancesCursorAndDoesNotRepeat(t *testing.T) {
	f := newStellarFixture(t)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000"))
	f.poll(t)

	if got := f.l.getCursor(); got != ledgerEnd(1000) {
		t.Errorf("cursor = %d, want end of head ledger %d", got, ledgerEnd(1000))
	}

	// Next cycle: cursor passed to Horizon is past the old payment.
	f.h.mu.Lock()
	f.h.head = 1001
	f.h.mu.Unlock()
	f.h.add(f.deposit, payment(toid(1001, 1, 1), f.user, f.deposit, "2.0000000"))
	f.poll(t)

	if f.pub.count() != 2 {
		t.Fatalf("events = %d, want 2 (no duplicates)", f.pub.count())
	}
	if f.l.getCursor() != ledgerEnd(1001) {
		t.Errorf("cursor = %d", f.l.getCursor())
	}
}

func TestStellarPoll_FreshListenerStartsAtHeadWithoutBackfill(t *testing.T) {
	f := newStellarFixture(t)
	f.l = NewStellarListener(f.l.chain, f.l.watched, f.pub, f.store, nil, false) // cursor 0
	f.h.add(f.deposit, payment(toid(500, 1, 1), f.user, f.deposit, "1.0000000")) // history

	f.poll(t)

	if f.pub.count() != 0 {
		t.Errorf("backfilled history: %d events", f.pub.count())
	}
	if f.l.getCursor() != ledgerEnd(1000) || f.store.savedBlock() != ledgerEnd(1000) {
		t.Errorf("cursor=%d persisted=%d, want %d", f.l.getCursor(), f.store.savedBlock(), ledgerEnd(1000))
	}
	if f.h.requestCount("/payments") != 0 {
		t.Error("fresh listener must not read payments")
	}
}

func TestStellarPoll_FailedAccountHoldsCursorAndNeverDuplicatesTheOthers(t *testing.T) {
	f := newStellarFixture(t)
	second := acct(3)
	f.l.watched = &fakeRegistry{list: []string{f.deposit, second}}
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "1.0000000"))
	f.h.add(second, payment(toid(951, 1, 1), f.user, second, "2.0000000"))
	f.h.setFailure(second, http.StatusInternalServerError)

	f.poll(t)
	if f.pub.count() != 1 {
		t.Fatalf("events = %d, want 1 (only the healthy account)", f.pub.count())
	}
	if got := f.l.getCursor(); got != ledgerEnd(900) {
		t.Errorf("cursor advanced to %d despite a failed account", got)
	}

	f.h.setFailure(second, 0) // Horizon recovers
	f.poll(t)
	if f.pub.count() != 2 {
		t.Errorf("events = %d, want 2: the failed account's payment recovered, the first not repeated", f.pub.count())
	}
	if f.l.getCursor() != ledgerEnd(1000) {
		t.Errorf("cursor = %d after recovery", f.l.getCursor())
	}
}

func TestStellarPoll_SkipsInvalidWatchedAddresses(t *testing.T) {
	f := newStellarFixture(t)
	f.l.watched = &fakeRegistry{list: []string{"not-an-address", "0x00000000000000000000000000000000000000aa", f.deposit}}
	f.poll(t)
	for _, r := range f.h.requests {
		if strings.Contains(r, "not-an-address") || strings.Contains(r, "0x0000") {
			t.Errorf("queried an invalid watched address: %s", r)
		}
	}
	if f.h.requestCount("/accounts/"+f.deposit) != 1 {
		t.Error("valid account was not queried")
	}
}

func TestStellarPoll_HorizonErrorsSurface(t *testing.T) {
	f := newStellarFixture(t)
	f.h.srv.Close() // connection refused
	if err := f.l.poll(context.Background()); err == nil {
		t.Error("expected an error when Horizon is unreachable")
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer bad.Close()
	f.l.chain.RPC.HTTP = bad.URL
	if err := f.l.poll(context.Background()); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("malformed body err = %v", err)
	}

	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"_embedded": map[string]any{"records": []any{}}})
	}))
	defer empty.Close()
	f.l.chain.RPC.HTTP = empty.URL
	if err := f.l.poll(context.Background()); err == nil || !strings.Contains(err.Error(), "no ledgers") {
		t.Errorf("empty ledgers err = %v", err)
	}
}

func TestStellarPoll_RateLimitIsAnErrorNotACrash(t *testing.T) {
	f := newStellarFixture(t)
	f.h.setFailure(f.deposit, http.StatusTooManyRequests)
	f.poll(t) // per-account failures are logged, not returned
	if f.l.getCursor() != ledgerEnd(900) {
		t.Error("cursor moved despite a rate-limited account")
	}
}

func TestStellarStart_LoadsCursorPollsImmediatelyAndFlushesOnShutdown(t *testing.T) {
	old := stellarPollInterval
	stellarPollInterval = 20 * time.Millisecond
	defer func() { stellarPollInterval = old }()

	f := newStellarFixture(t)
	f.l = NewStellarListener(f.l.chain, f.l.watched, f.pub, f.store, nil, false)
	f.store.loaded = ledgerEnd(900)
	f.h.add(f.deposit, payment(toid(950, 1, 1), f.user, f.deposit, "3.0000000", withMemo("text", "u1")))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()

	waitFor(t, "deposit event", func() bool { return f.pub.count() == 1 })
	waitFor(t, "cursor at head", func() bool { return f.l.getCursor() == ledgerEnd(1000) })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	if f.store.savedBlock() != ledgerEnd(1000) {
		t.Errorf("persisted cursor = %d, want %d (shutdown flush)", f.store.savedBlock(), ledgerEnd(1000))
	}
}

func TestStellarStart_ReportsHorizonOutageToStatus(t *testing.T) {
	f := newStellarFixture(t)
	status := &fakeStatus{}
	f.l.status = status
	f.h.srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.l.Start(ctx) }()
	waitFor(t, "status error", func() bool { return status.errorCount() > 0 })
	cancel()
	<-done
}

func TestParseStellarAmount(t *testing.T) {
	tests := []struct {
		in       string
		decimals int
		want     string
		ok       bool
	}{
		{"12.3400000", 7, "123400000", true},
		{"0.0000001", 7, "1", true},
		{"1", 7, "10000000", true},
		{"1.5", 7, "15000000", true},
		{"922337203685.4775807", 7, "9223372036854775807", true}, // max int64 stroops
		{"1.23456789", 7, "12345678", true},                      // finer than supported truncates
		{"", 7, "", false},
		{"-1.0", 7, "", false},
		{"abc", 7, "", false},
		{"1.2.3", 7, "", false},
	}
	for _, tt := range tests {
		got, ok := parseStellarAmount(tt.in, tt.decimals)
		if ok != tt.ok || (ok && got.String() != tt.want) {
			t.Errorf("parseStellarAmount(%q) = %v, %v; want %s, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestLedgerEnd(t *testing.T) {
	if got := ledgerEnd(1); got != 2<<32-1 {
		t.Errorf("ledgerEnd(1) = %d", got)
	}
	if toid(5, 9, 9) > ledgerEnd(5) || toid(6, 0, 0) <= ledgerEnd(5) {
		t.Error("ledger boundaries are inconsistent")
	}
}

func TestStellarSeenOps_Bounded(t *testing.T) {
	f := newStellarFixture(t)
	for i := 0; i < maxSeenOps+5; i++ {
		f.l.markSeen(uint64(i + 1))
	}
	f.l.mu.Lock()
	n := len(f.l.seen)
	f.l.mu.Unlock()
	if n > maxSeenOps {
		t.Errorf("seen grew to %d", n)
	}
}
