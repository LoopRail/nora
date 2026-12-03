package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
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

	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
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

	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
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

	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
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

	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, &recPub{err: context.DeadlineExceeded})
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

	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 2 || st.pendingCount() != 0 {
		t.Errorf("published=%d pending=%d, want 2 and 0", len(pub.events), st.pendingCount())
	}
}

// quirkyChainNode behaves like Base, Celo and Arbitrum: a request for FULL blocks
// contains a transaction type go-ethereum cannot decode (OP-stack deposit txs, Arbitrum
// internal txs), while a request for the hash only works. Found with live data: on
// those chains nothing was ever confirmed because the re-org check decoded whole blocks.
func quirkyChainNode(t *testing.T, head, blockNum uint64, blockHash string) *ethclient.Client {
	t.Helper()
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
		case "eth_getBlockByNumber":
			var full bool
			_ = json.Unmarshal(req.Params[1], &full)
			block := map[string]any{
				"number": fmt.Sprintf("0x%x", blockNum), "hash": blockHash,
				"parentHash": "0x" + strings.Repeat("01", 32), "sha3Uncles": types.EmptyUncleHash.Hex(),
				"stateRoot": "0x" + strings.Repeat("02", 32), "transactionsRoot": types.EmptyTxsHash.Hex(),
				"receiptsRoot": types.EmptyReceiptsHash.Hex(), "logsBloom": "0x" + strings.Repeat("00", 256),
				"difficulty": "0x0", "gasLimit": "0x1c9c380", "gasUsed": "0x0", "timestamp": "0x6553f100",
				"extraData": "0x", "mixHash": "0x" + strings.Repeat("00", 32), "nonce": "0x0000000000000000",
				"uncles": []any{}, "size": "0x200",
			}
			if full {
				// an OP-stack style deposit transaction, type 0x7e
				block["transactions"] = []any{map[string]any{
					"type": "0x7e", "hash": "0x" + strings.Repeat("ab", 32), "from": "0x" + strings.Repeat("00", 20),
					"to": "0x" + strings.Repeat("11", 20), "gas": "0x5208", "input": "0x", "value": "0x0",
					"sourceHash": "0x" + strings.Repeat("cd", 32), "mint": "0x0", "nonce": "0x0",
					"blockHash": blockHash, "blockNumber": fmt.Sprintf("0x%x", blockNum), "transactionIndex": "0x0",
				}}
			} else {
				block["transactions"] = []any{"0x" + strings.Repeat("ab", 32)}
			}
			resp["result"] = block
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
	return c
}

func TestEVMTracker_ConfirmsOnChainsWhoseBlocksGoEthereumCannotDecode(t *testing.T) {
	hash := common.HexToHash("0xfeedface").Hex()
	client := quirkyChainNode(t, 100, 90, hash)

	// sanity: this node really does defeat BlockByNumber, as Base, Celo and Arbitrum do
	if _, err := client.BlockByNumber(context.Background(), big.NewInt(90)); err == nil {
		t.Fatal("the fake node should produce an undecodable block")
	}

	st, pub := newMemStore(evmEvent("0xaa", 90, hash)), &recPub{}
	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 1 || pub.events[0].Status != domain.Confirmed || st.pendingCount() != 0 {
		t.Fatalf("published %d, pending %d; a deposit on such a chain must still confirm", len(pub.events), st.pendingCount())
	}
}

func TestEVMTracker_StillDetectsAReorgOnThoseChains(t *testing.T) {
	client := quirkyChainNode(t, 100, 90, common.HexToHash("0xfeedface").Hex())
	st, pub := newMemStore(evmEvent("0xaa", 90, common.HexToHash("0xdead").Hex())), &recPub{} // recorded under another hash
	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 0 || st.pendingCount() != 0 {
		t.Errorf("published %d, pending %d; a re-orged deposit must be dropped, not confirmed", len(pub.events), st.pendingCount())
	}
}

func TestEVMTracker_ABlockTheNodeDoesNotHaveIsRetriedNotDropped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		result := any(nil) // eth_getBlockByNumber -> null
		if req.Method == "eth_blockNumber" {
			result = "0x64"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer srv.Close()
	client, _ := ethclient.Dial(srv.URL)
	defer client.Close()

	st, pub := newMemStore(evmEvent("0xaa", 90, common.HexToHash("0x1").Hex())), &recPub{}
	ct := NewEVMConfirmationTracker(domain.Chain{ChainID: 1, Confirmations: 5}, st, pub)
	if err := ct.check(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 0 || st.pendingCount() != 1 {
		t.Errorf("published %d, pending %d; a missing answer is not a re-org: keep it pending and retry", len(pub.events), st.pendingCount())
	}
}
