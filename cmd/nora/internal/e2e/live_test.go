package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/ports"
)

// Live tests run against the real public networks (testnets and mainnet, read-only).
// They are off unless NORA_LIVE=1, so ordinary test runs never depend on the internet:
//
//	NORA_LIVE=1 go test ./cmd/nora -run TestLive -v
//
// They take REAL recent transfers from each chain, feed them through the actual
// listeners and confirmation trackers, and compare the result with an independent
// read of the same data. That checks the indexer against what the chains really
// emit, not against mocks written from documentation. Nothing is sent or signed.

func liveOnly(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("live tests skipped with -short")
	}
	if os.Getenv("NORA_LIVE") != "1" {
		t.Skip("live network test: set NORA_LIVE=1 to run")
	}
}

// liveTiming polls politely: public RPCs rate-limit.
var liveTiming = blockchain.Timing{EVMPoll: 2 * time.Second, EVMGapFill: 5 * time.Second, ConfirmCheck: 2 * time.Second}

var liveClient = &http.Client{Timeout: 40 * time.Second}

// scrubFor hides the endpoint (and any API key in it) from error text.
func scrubFor(text, endpoint string) string {
	if endpoint == "" {
		return text
	}
	return strings.ReplaceAll(text, endpoint, domain.RedactURL(endpoint))
}

func liveRPC(t *testing.T, url, method string, params []any, out any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp, err := liveClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %s", method, scrubFor(err.Error(), url))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("%s: HTTP %d, not JSON", method, resp.StatusCode)
	}
	if env.Error != nil {
		if msg := strings.ToLower(env.Error.Message); strings.Contains(msg, "limit") || strings.Contains(msg, "too many") || strings.Contains(msg, "rate") {
			t.Skipf("the public RPC is rate limiting us (%s): try again later or use a provider URL", env.Error.Message)
		}
		t.Fatalf("%s: RPC error %d: %s", method, env.Error.Code, env.Error.Message)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("%s: decode: %v", method, err)
		}
	}
}

func liveGET(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := liveClient.Get(url)
	if err != nil {
		t.Fatalf("GET: %s", scrubFor(err.Error(), url))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: HTTP %d", strings.SplitN(url, "?", 2)[0], resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("GET decode: %v", err)
	}
}

// shippedChains loads the chains from the repo's own config files, so the live
// tests exercise exactly what would be deployed.
func shippedChains(t *testing.T, name string) map[string]domain.Chain {
	t.Helper()
	switch name {
	case "testnet": // via the dev config, which also reads config/.env.dev for the Solana key
		cfg, err := config.LoadConfig(filepath.Join("..", "..", "..", "..", "config", "config.dev.yaml"))
		if err != nil {
			t.Skipf("cannot load the dev config (a HELIUS_API_KEY is needed for Solana devnet): %v", err)
		}
		return cfg.Chains()
	case "mainnet":
		if os.Getenv("HELIUS_API_KEY") == "" { // only Solana's entry needs it; EVM/Stellar tests don't use it
			t.Setenv("HELIUS_API_KEY", "unused-in-this-test")
		}
		cfg, err := config.LoadChains(filepath.Join("..", "..", "..", "..", "config", "mainnet.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Domain()
	}
	t.Fatalf("unknown config %q", name)
	return nil
}

func chainNamed(t *testing.T, set, name string) domain.Chain {
	t.Helper()
	c, ok := shippedChains(t, set)[name]
	if !ok {
		t.Fatalf("%s has no chain %q", set, name)
	}
	return c
}

// --- every shipped chain verifies against its real network --------------------------

func TestLive_ShippedChainsVerifyAgainstTheirRealNetworks(t *testing.T) {
	liveOnly(t)
	sets := map[string]map[string]domain.Chain{"testnet": shippedChains(t, "testnet")}
	if os.Getenv("HELIUS_API_KEY") != "" {
		cfg, err := config.LoadConfig(filepath.Join("..", "..", "..", "..", "config", "config.prod.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		sets["mainnet"] = cfg.Chains()
	} else {
		t.Log("HELIUS_API_KEY is not set: skipping the mainnet config (Solana mainnet needs it)")
	}

	for set, chains := range sets {
		for name, chain := range chains {
			t.Run(set+"/"+name, func(t *testing.T) {
				v, err := blockchain.NewVerifier(chain)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range v.Verify(context.Background()) {
					t.Logf("%-4s %-22s %s", c.Status, c.Name, c.Detail)
					if c.Status == ports.CheckFail {
						t.Errorf("FAILED %s: %s", c.Name, c.Detail)
					}
				}
			})
		}
	}
}

// --- EVM: replay a real recent token transfer ---------------------------------------

var transferTopic0 = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

type rawLog struct {
	Address         string   `json:"address"`
	Topics          []string `json:"topics"`
	Data            string   `json:"data"`
	BlockNumber     string   `json:"blockNumber"`
	BlockHash       string   `json:"blockHash"`
	TransactionHash string   `json:"transactionHash"`
	LogIndex        string   `json:"logIndex"`
}

func hexU(t *testing.T, s string) uint64 {
	t.Helper()
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
	if err != nil {
		t.Fatalf("bad hex %q", s)
	}
	return v
}

func topicAddr(topic string) string { return "0x" + strings.ToLower(topic[len(topic)-40:]) }

// recentTransfer finds a real, recent, non-trivial Transfer from the chain's event emitter.
func recentTransfer(t *testing.T, chain domain.Chain, tok domain.Token) (rawLog, *big.Int) {
	t.Helper()
	var head string
	liveRPC(t, chain.RPC.HTTP, "eth_blockNumber", nil, &head)
	h := hexU(t, head)

	for _, window := range []uint64{60, 250, 1000, 4000} {
		var logs []rawLog
		liveRPC(t, chain.RPC.HTTP, "eth_getLogs", []any{map[string]any{
			"fromBlock": fmt.Sprintf("0x%x", h-window), "toBlock": head,
			"address": tok.EmitterAddress(), "topics": []any{transferTopic0},
		}}, &logs)
		for i := len(logs) - 1; i >= 0; i-- { // newest first
			l := logs[i]
			if len(l.Topics) != 3 {
				continue
			}
			amount := tok.ScaleEventAmount(new(big.Int).SetBytes(hexBytes(l.Data)))
			from, to := topicAddr(l.Topics[1]), topicAddr(l.Topics[2])
			if amount.Sign() > 0 && from != to && to != "0x0000000000000000000000000000000000000000" && from != "0x0000000000000000000000000000000000000000" {
				return l, amount
			}
		}
	}
	t.Skipf("no recent transfer of %s found on %s: a quiet network, nothing to replay", tok.Symbol, chain.Name)
	return rawLog{}, nil
}

func hexBytes(hexStr string) []byte {
	return common.FromHex(hexStr)
}

func replayEVM(t *testing.T, chain domain.Chain) {
	t.Helper()
	chain.RPC.WSS = "" // poll: gentle on public RPCs and independent of WebSocket support
	tok := chain.Tokens[0]

	raw, wantAmount := recentTransfer(t, chain, tok)
	block := hexU(t, raw.BlockNumber)
	logIndex := uint(hexU(t, raw.LogIndex))
	wantFrom, wantTo := topicAddr(raw.Topics[1]), topicAddr(raw.Topics[2])
	t.Logf("replaying a real transfer: block %d, tx %s.., %s -> %s, %s base units", block, raw.TransactionHash[:12], wantFrom[:10], wantTo[:10], wantAmount)

	ix := newIndexerOnChain(t, chain)
	ix.timing, ix.timeout = liveTiming, 90*time.Second
	ix.watch(wantTo)
	if err := ix.store.SaveLastBlock(context.Background(), chain.ChainID, block-1); err != nil {
		t.Fatal(err)
	}
	ix.start()

	ev := ix.waitEvent("the real transfer to be reported", isLog(common.HexToHash(raw.TransactionHash), logIndex, domain.Pending))

	if string(ev.To) != wantTo || string(ev.From) != wantFrom || ev.Direction != domain.Incoming {
		t.Errorf("parties: %+v, want %s -> %s incoming", ev, wantFrom, wantTo)
	}
	if ev.Amount.Cmp(wantAmount) != 0 {
		t.Errorf("amount %s, want %s (decoded independently from the raw log)", ev.Amount, wantAmount)
	}
	if ev.BlockNum != block || ev.BlockHash != raw.BlockHash || ev.TxHash != raw.TransactionHash || ev.ChainID != chain.ChainID {
		t.Errorf("chain data: %+v vs raw block %d %s", ev, block, raw.BlockHash)
	}
	if ev.Token != domain.Address(common.HexToAddress(tok.Address).Hex()) {
		t.Errorf("token = %s, want %s", ev.Token, common.HexToAddress(tok.Address).Hex())
	}

	// A block that deep must also confirm, which exercises the real block-hash (re-org) check.
	ix.waitEvent("the real transfer to be confirmed", isLog(common.HexToHash(raw.TransactionHash), logIndex, domain.Confirmed))

	// Arc: the same transfer is logged by the ERC-20 interface in 6 decimals. It must agree.
	if tok.EventAddress != "" {
		var rcpt struct {
			Logs []rawLog `json:"logs"`
		}
		liveRPC(t, chain.RPC.HTTP, "eth_getTransactionReceipt", []any{raw.TransactionHash}, &rcpt)
		for _, l := range rcpt.Logs {
			if strings.EqualFold(l.Address, tok.Address) && len(l.Topics) == 3 && topicAddr(l.Topics[1]) == wantFrom && topicAddr(l.Topics[2]) == wantTo {
				if got := new(big.Int).SetBytes(hexBytes(l.Data)); got.Cmp(ev.Amount) != 0 {
					t.Errorf("the emitter log scaled to %s but the ERC-20 interface logged %s for the same transfer", ev.Amount, got)
				} else {
					t.Logf("cross-check: the ERC-20 interface logged the same %s base units", got)
				}
			}
		}
	}
}

func TestLive_ReplayRealEVMTransfers(t *testing.T) {
	liveOnly(t)
	cases := []struct{ set, name string }{
		{"testnet", "arc_testnet"}, {"testnet", "celo_sepolia"},
		{"mainnet", "base"}, {"mainnet", "celo"}, {"mainnet", "arbitrum"}, {"mainnet", "arc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { replayEVM(t, chainNamed(t, c.set, c.name)) })
	}
}

// --- Solana: replay a real USDC transfer from devnet -------------------------------

type solTransfer struct {
	sig    string
	slot   uint64
	owner  string // the wallet that received the USDC (read from the transaction's token balances)
	amount string // base units
}

// findSolanaTransfers returns real recent USDC transfers on the mint, newest first,
// with the receiving wallet worked out independently from the transaction's own
// token balances (not from nora's token-account derivation).
func findSolanaTransfers(t *testing.T, rpcURL, mint string, want int) []solTransfer {
	t.Helper()
	var sigs []struct {
		Signature string `json:"signature"`
		Slot      uint64 `json:"slot"`
		Err       any    `json:"err"`
	}
	liveRPC(t, rpcURL, "getSignaturesForAddress", []any{mint, map[string]any{"limit": 40, "commitment": "finalized"}}, &sigs)

	type ix struct {
		ProgramID string `json:"programId"`
		Parsed    *struct {
			Type string         `json:"type"`
			Info map[string]any `json:"info"`
		} `json:"parsed"`
	}
	var found []solTransfer
	for _, s := range sigs {
		if s.Err != nil || len(found) >= want {
			continue
		}
		var tx struct {
			Transaction struct {
				Message struct {
					AccountKeys  []struct{ Pubkey string } `json:"accountKeys"`
					Instructions []ix                      `json:"instructions"`
				} `json:"message"`
			} `json:"transaction"`
			Meta struct {
				Inner []struct {
					Instructions []ix `json:"instructions"`
				} `json:"innerInstructions"`
				PostTokenBalances []struct {
					AccountIndex int    `json:"accountIndex"`
					Mint         string `json:"mint"`
					Owner        string `json:"owner"`
				} `json:"postTokenBalances"`
			} `json:"meta"`
		}
		liveRPC(t, rpcURL, "getTransaction", []any{s.Signature, map[string]any{"encoding": "jsonParsed", "maxSupportedTransactionVersion": 0, "commitment": "finalized"}}, &tx)

		all := tx.Transaction.Message.Instructions
		for _, in := range tx.Meta.Inner {
			all = append(all, in.Instructions...)
		}
		for _, in := range all {
			if in.ProgramID != "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA" || in.Parsed == nil {
				continue
			}
			if in.Parsed.Type != "transfer" && in.Parsed.Type != "transferChecked" {
				continue
			}
			dest, _ := in.Parsed.Info["destination"].(string)
			amount, _ := in.Parsed.Info["amount"].(string)
			if ta, ok := in.Parsed.Info["tokenAmount"].(map[string]any); ok {
				amount, _ = ta["amount"].(string)
			}
			if dest == "" || amount == "" || amount == "0" {
				continue
			}
			for i, k := range tx.Transaction.Message.AccountKeys {
				if k.Pubkey != dest {
					continue
				}
				for _, b := range tx.Meta.PostTokenBalances {
					if b.AccountIndex == i && b.Mint == mint && b.Owner != "" {
						found = append(found, solTransfer{s.Signature, s.Slot, b.Owner, amount})
					}
				}
			}
			if len(found) > 0 && found[len(found)-1].sig == s.Signature {
				break // one transfer per transaction is enough
			}
		}
	}
	return found
}

func TestLive_ReplayRealSolanaDeposits(t *testing.T) {
	liveOnly(t)
	chain := chainNamed(t, "testnet", "solana_devnet")
	chain.RPC.WSS = "" // poll
	transfers := findSolanaTransfers(t, chain.RPC.HTTP, chain.Tokens[0].Address, 2)
	if len(transfers) == 0 {
		t.Skip("no recent USDC transfer found on devnet: nothing to replay")
	}
	tr := transfers[0]
	t.Logf("replaying a real devnet transfer: slot %d, sig %s.., %s base units to %s..", tr.slot, tr.sig[:12], tr.amount, tr.owner[:8])

	ix := newIndexerOnChain(t, chain)
	ix.timing, ix.timeout = liveTiming, 120*time.Second
	ix.watch(tr.owner)
	if err := ix.store.SaveLastBlock(context.Background(), chain.ChainID, tr.slot-1); err != nil {
		t.Fatal(err)
	}

	// A second real transfer, recorded as pending: the real confirmation tracker must see
	// from getSignatureStatuses that it is finalized and confirm it.
	var tracked *solTransfer
	if len(transfers) > 1 && transfers[1].sig != tr.sig {
		tracked = &transfers[1]
		amt, _ := new(big.Int).SetString(tracked.amount, 10)
		err := ix.store.SavePending(context.Background(), chain.ChainID, domain.TransferEvent{
			TxHash: tracked.sig, ChainID: chain.ChainID, To: domain.Address(tracked.owner), Amount: amt,
			BlockNum: tracked.slot, Direction: domain.Incoming, Status: domain.Pending, Timestamp: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ix.start()

	ev := ix.waitEvent("the real deposit to be reported", func(e domain.TransferEvent) bool { return e.TxHash == tr.sig })
	wantAmount, _ := new(big.Int).SetString(tr.amount, 10)
	if string(ev.To) != tr.owner || ev.Amount.Cmp(wantAmount) != 0 || ev.Direction != domain.Incoming || ev.BlockNum != tr.slot || ev.ChainID != chain.ChainID {
		t.Errorf("event %+v\nwant %s base units to %s at slot %d", ev, tr.amount, tr.owner, tr.slot)
	}
	if ev.Status != domain.Confirmed {
		t.Errorf("a finalized transaction should be reported as confirmed, got %s", ev.Status)
	}

	if tracked != nil {
		got := ix.waitEvent("the real tracker to confirm the second transfer", func(e domain.TransferEvent) bool {
			return e.TxHash == tracked.sig && e.Status == domain.Confirmed
		})
		t.Logf("tracker confirmed a real finalized transaction via getSignatureStatuses (slot %d)", got.BlockNum)
		ix.waitPendingCount(0)
	}
}

// --- Stellar: replay a real USDC payment from testnet -------------------------------

type stellarPayment struct {
	id       uint64
	hash     string
	from, to string
	amount   string
	ledger   uint64
	memo     string
}

func findStellarPayment(t *testing.T, horizon, code, issuer string) (stellarPayment, bool) {
	t.Helper()
	next := strings.TrimRight(horizon, "/") + "/payments?order=desc&limit=200&include_failed=false&join=transactions"
	for page := 0; page < 8 && next != ""; page++ {
		var resp struct {
			Links struct {
				Next struct{ Href string } `json:"next"`
			} `json:"_links"`
			Embedded struct {
				Records []struct {
					PagingToken     string `json:"paging_token"`
					Type            string `json:"type"`
					AssetCode       string `json:"asset_code"`
					AssetIssuer     string `json:"asset_issuer"`
					From            string `json:"from"`
					To              string `json:"to"`
					Amount          string `json:"amount"`
					ToMuxedID       any    `json:"to_muxed_id"`
					TransactionHash string `json:"transaction_hash"`
					Successful      bool   `json:"transaction_successful"`
					Transaction     *struct {
						Ledger   uint64 `json:"ledger"`
						MemoType string `json:"memo_type"`
						Memo     string `json:"memo"`
					} `json:"transaction"`
				} `json:"records"`
			} `json:"_embedded"`
		}
		liveGET(t, next, &resp)
		for _, r := range resp.Embedded.Records {
			if r.Type != "payment" || r.AssetCode != code || r.AssetIssuer != issuer || !r.Successful || r.Transaction == nil {
				continue
			}
			if r.From == r.To || r.To == issuer || r.Amount == "" || strings.Trim(r.Amount, "0.") == "" {
				continue
			}
			id, err := strconv.ParseUint(r.PagingToken, 10, 64)
			if err != nil {
				continue
			}
			memo := ""
			if r.ToMuxedID != nil {
				memo = fmt.Sprint(r.ToMuxedID)
			} else if r.Transaction.MemoType != "" && r.Transaction.MemoType != "none" {
				memo = r.Transaction.Memo
			}
			return stellarPayment{id, r.TransactionHash, r.From, r.To, r.Amount, r.Transaction.Ledger, memo}, true
		}
		next = resp.Links.Next.Href
	}
	return stellarPayment{}, false
}

func TestLive_ReplayRealStellarPayment(t *testing.T) {
	liveOnly(t)
	chain := chainNamed(t, "testnet", "stellar_testnet")
	tok := chain.Tokens[0]
	p, ok := findStellarPayment(t, chain.RPC.HTTP, tok.Symbol, tok.Address)
	if !ok {
		t.Skip("no recent USDC payment found on the Stellar testnet: nothing to replay")
	}
	t.Logf("replaying a real testnet payment: ledger %d, tx %s.., %s USDC to %s.., memo %q", p.ledger, p.hash[:12], p.amount, p.to[:8], p.memo)

	ix := newIndexerOnChain(t, chain)
	ix.timeout = 60 * time.Second
	ix.watch(p.to)
	if err := ix.store.SaveLastBlock(context.Background(), chain.ChainID, p.id-1); err != nil {
		t.Fatal(err)
	}
	ix.start()

	ev := ix.waitEvent("the real payment to be reported", func(e domain.TransferEvent) bool {
		return e.TxHash == p.hash && e.LogIndex == uint(p.id&0xFFF)
	})

	whole, frac, _ := strings.Cut(p.amount, ".")
	wantAmount, _ := new(big.Int).SetString(whole+(frac + "0000000")[:7], 10)
	if string(ev.To) != p.to || string(ev.From) != p.from || ev.Direction != domain.Incoming {
		t.Errorf("parties: %+v, want %s -> %s", ev, p.from, p.to)
	}
	if ev.Amount.Cmp(wantAmount) != 0 {
		t.Errorf("amount %s, want %s (7 decimals, from %q)", ev.Amount, wantAmount, p.amount)
	}
	if ev.BlockNum != p.ledger || ev.Memo != p.memo || ev.Status != domain.Confirmed || ev.Token != domain.Address(tok.Address) {
		t.Errorf("ledger/memo/status/token: %+v, want ledger %d memo %q confirmed", ev, p.ledger, p.memo)
	}
}
