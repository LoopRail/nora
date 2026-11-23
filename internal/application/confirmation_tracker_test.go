package application

import (
	"context"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

// evmNode serves a fixed head and one canonical block, returning that block's hash.
func evmNode(t *testing.T, head uint64, blockNum uint64) (*ethclient.Client, common.Hash) {
	t.Helper()
	h := &types.Header{
		ParentHash:  common.HexToHash("0x01"),
		UncleHash:   types.EmptyUncleHash,
		TxHash:      types.EmptyTxsHash,
		ReceiptHash: types.EmptyReceiptsHash,
		Difficulty:  big.NewInt(0),
		Number:      new(big.Int).SetUint64(blockNum),
		GasLimit:    30_000_000,
		Time:        1_700_000_000,
	}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var block map[string]any
	_ = json.Unmarshal(raw, &block)
	block["transactions"] = []any{}
	block["uncles"] = []any{}

	srv := jsonRPCServer(t, map[string]any{
		"eth_blockNumber":      "0x" + big.NewInt(int64(head)).Text(16),
		"eth_getBlockByNumber": block,
	})
	c, err := ethclient.Dial(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, h.Hash()
}

func evmEvent(tx string, blockNum uint64, blockHash string) domain.TransferEvent {
	return domain.TransferEvent{
		TxHash: tx, ChainID: 1, BlockNum: blockNum, BlockHash: blockHash,
		Amount: big.NewInt(1), Status: domain.Pending, Timestamp: time.Now(),
	}
}

func TestEVMTracker_ConfirmsAfterEnoughConfirmations(t *testing.T) {
	client, hash := evmNode(t, 100, 90)
	ev := evmEvent("0xaa", 90, hash.Hex())
	st, pub := newMemStore(ev), &recPub{}

	ct := NewConfirmationTracker(config.ChainConfig{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 1 || pub.events[0].Status != domain.Confirmed {
		t.Fatalf("published: %+v", pub.events)
	}
	if st.pendingCount() != 0 {
		t.Error("confirmed event should be removed from pending")
	}
}

func TestEVMTracker_WaitsForConfirmations(t *testing.T) {
	client, hash := evmNode(t, 93, 90) // 4 confirmations (90..93)
	st, pub := newMemStore(evmEvent("0xaa", 90, hash.Hex())), &recPub{}

	ct := NewConfirmationTracker(config.ChainConfig{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 0 || st.pendingCount() != 1 {
		t.Errorf("event handled too early: published=%d pending=%d", len(pub.events), st.pendingCount())
	}
}

func TestEVMTracker_ReorgDropsEventWithoutPublishing(t *testing.T) {
	client, _ := evmNode(t, 100, 90)
	st, pub := newMemStore(evmEvent("0xaa", 90, common.HexToHash("0xdead").Hex())), &recPub{}

	ct := NewConfirmationTracker(config.ChainConfig{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 0 {
		t.Errorf("re-orged event must not be published: %+v", pub.events)
	}
	if st.pendingCount() != 0 {
		t.Error("re-orged event should be deleted")
	}
}

func TestEVMTracker_PublishFailureKeepsPending(t *testing.T) {
	client, hash := evmNode(t, 100, 90)
	st := newMemStore(evmEvent("0xaa", 90, hash.Hex()))

	ct := NewConfirmationTracker(config.ChainConfig{ChainID: 1, Confirmations: 5}, st, &recPub{err: context.DeadlineExceeded})
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if st.pendingCount() != 1 {
		t.Error("event lost although publish failed")
	}
}

func TestEVMTracker_SameTxDifferentLogIndexAreIndependent(t *testing.T) {
	client, hash := evmNode(t, 100, 90)
	a, b := evmEvent("0xaa", 90, hash.Hex()), evmEvent("0xaa", 90, hash.Hex())
	b.LogIndex = 1
	st, pub := newMemStore(a, b), &recPub{}

	ct := NewConfirmationTracker(config.ChainConfig{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 2 || st.pendingCount() != 0 {
		t.Errorf("published=%d pending=%d, want 2 and 0", len(pub.events), st.pendingCount())
	}
}
