package application

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

func sigN(b byte) solana.Signature {
	var s solana.Signature
	for i := range s {
		s[i] = b
	}
	return s
}

func svmEvent(sig solana.Signature, idx uint, age time.Duration) domain.TransferEvent {
	return domain.TransferEvent{
		TxHash: sig.String(), LogIndex: idx, ChainID: 900, Amount: big.NewInt(1),
		Status: domain.Pending, Timestamp: time.Now().Add(-age),
	}
}

func TestSVMTracker_ConfirmsFinalizedKeepsOthersDropsFailed(t *testing.T) {
	finalized := svmEvent(sigN(1), 0, time.Minute)
	processed := svmEvent(sigN(2), 0, time.Minute)
	failed := svmEvent(sigN(3), 0, time.Minute)
	unknownFresh := svmEvent(sigN(4), 0, time.Minute)
	unknownStale := svmEvent(sigN(5), 0, svmDropAfter+time.Minute)

	byTx := map[string]any{
		finalized.TxHash:    map[string]any{"slot": 5, "confirmations": nil, "err": nil, "confirmationStatus": "finalized"},
		processed.TxHash:    map[string]any{"slot": 5, "confirmations": 3, "err": nil, "confirmationStatus": "confirmed"},
		failed.TxHash:       map[string]any{"slot": 5, "confirmations": nil, "err": map[string]any{"InstructionError": []any{0, "Custom"}}, "confirmationStatus": "finalized"},
		unknownFresh.TxHash: nil,
		unknownStale.TxHash: nil,
	}
	st := newMemStore(finalized, processed, failed, unknownFresh, unknownStale)
	pub := &recPub{}

	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, st, pub)

	// The server answers per requested signature, so request order is irrelevant.
	server := statusEchoServer(t, byTx)
	client := rpc.New(server.URL)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}

	if len(pub.events) != 1 || pub.events[0].TxHash != finalized.TxHash || pub.events[0].Status != domain.Confirmed {
		t.Fatalf("published: %+v", pub.events)
	}
	if got := st.pendingCount(); got != 2 { // processed + unknownFresh remain
		t.Errorf("pending left = %d, want 2", got)
	}
	for _, kept := range []string{processed.TxHash, unknownFresh.TxHash} {
		if _, ok := st.pending[key(kept, 0)]; !ok {
			t.Errorf("%s should still be pending", kept)
		}
	}
}

func TestSVMTracker_PublishFailureKeepsPending(t *testing.T) {
	ev := svmEvent(sigN(1), 0, time.Minute)
	st := newMemStore(ev)
	pub := &recPub{err: errors.New("sink full")}

	server := statusEchoServer(t, map[string]any{
		ev.TxHash: map[string]any{"slot": 5, "confirmations": nil, "err": nil, "confirmationStatus": "finalized"},
	})
	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, st, pub)
	if err := ct.check(context.Background(), rpc.New(server.URL)); err != nil {
		t.Fatal(err)
	}
	if st.pendingCount() != 1 {
		t.Error("event deleted although publish failed; it would be lost")
	}
}

func TestSVMTracker_NothingPendingMakesNoRPCCall(t *testing.T) {
	calls := 0
	server := statusEchoServerCounting(t, nil, &calls)
	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, newMemStore(), &recPub{})
	if err := ct.check(context.Background(), rpc.New(server.URL)); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Errorf("made %d RPC calls with nothing pending", calls)
	}
}

func TestSVMTracker_LoadErrorPropagates(t *testing.T) {
	st := newMemStore()
	st.loadErr = errors.New("redis down")
	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, st, &recPub{})
	if err := ct.check(context.Background(), rpc.New("http://127.0.0.1:1")); err == nil {
		t.Error("expected load error")
	}
}

func TestSVMTracker_InvalidSignatureIsDropped(t *testing.T) {
	bad := domain.TransferEvent{TxHash: "not-a-signature", ChainID: 900, Amount: big.NewInt(1), Timestamp: time.Now()}
	st := newMemStore(bad)
	calls := 0
	server := statusEchoServerCounting(t, nil, &calls)

	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, st, &recPub{})
	if err := ct.check(context.Background(), rpc.New(server.URL)); err != nil {
		t.Fatal(err)
	}
	if st.pendingCount() != 0 {
		t.Error("unparseable signature should be dropped")
	}
}

func TestSVMTracker_BatchesLargeSets(t *testing.T) {
	var evs []domain.TransferEvent
	for i := 0; i < svmStatusBatch+10; i++ {
		var sig solana.Signature
		sig[0], sig[1] = byte(i), byte(i>>8)
		evs = append(evs, svmEvent(sig, 0, time.Minute))
	}
	calls := 0
	server := statusEchoServerCounting(t, map[string]any{}, &calls)

	ct := NewSVMConfirmationTracker(config.ChainConfig{ChainID: 900}, newMemStore(evs...), &recPub{})
	if err := ct.check(context.Background(), rpc.New(server.URL)); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("getSignatureStatuses calls = %d, want 2", calls)
	}
}
