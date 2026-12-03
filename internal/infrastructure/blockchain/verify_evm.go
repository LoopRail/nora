package blockchain

import (
	"context"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// ERC-20 decimals() selector.
var decimalsSelector = common.FromHex("0x313ce567")

type evmVerifier struct{ chain domain.Chain }

func (v *evmVerifier) Verify(ctx context.Context) []ports.Check {
	r := &report{chain: v.chain}

	cctx, cancel := withTimeout(ctx)
	defer cancel()
	client, err := ethclient.DialContext(cctx, v.chain.RPC.HTTP)
	if err != nil {
		r.failErr("rpc", "cannot connect", err)
		return r.checks
	}
	defer client.Close()

	id, err := client.ChainID(cctx)
	switch {
	case err != nil:
		r.failErr("chain id", "eth_chainId failed", err)
		return r.checks // nothing else is meaningful if we cannot even ask
	case id.Cmp(big.NewInt(v.chain.ChainID)) != 0:
		r.fail("chain id", "the node reports chain %s but the config says %d: this RPC belongs to a different network", id, v.chain.ChainID)
	default:
		r.ok("chain id", "%d", v.chain.ChainID)
	}

	head, err := client.BlockNumber(cctx)
	if err != nil {
		r.failErr("head", "eth_blockNumber failed", err)
	} else {
		r.ok("head", "block %d", head)
	}

	for _, tok := range v.chain.Tokens {
		v.checkToken(cctx, client, r, tok, head)
	}
	v.checkLogQueries(cctx, client, r, head)

	v.checkWebSocket(ctx, r)
	return r.checks
}

func (v *evmVerifier) checkToken(ctx context.Context, client *ethclient.Client, r *report, tok domain.Token, head uint64) {
	name := tokenName(tok)
	addr := common.HexToAddress(tok.Address)

	code, err := client.CodeAt(ctx, addr, nil)
	switch {
	case err != nil:
		r.failErr(name, "cannot read the contract", err)
		return
	case len(code) == 0:
		r.fail(name, "no contract at %s on this chain: wrong address or wrong network", tok.Address)
		return
	}

	out, err := client.CallContract(ctx, ethereum.CallMsg{To: &addr, Data: decimalsSelector}, nil)
	if err != nil || len(out) < 32 {
		r.fail(name+" decimals", "decimals() did not answer: is %s really an ERC-20?", tok.Address)
	} else if got := new(big.Int).SetBytes(out).Int64(); got != int64(tok.Decimals) {
		r.fail(name+" decimals", "the contract says %d decimals but the config says %d: every amount would be off by 10^%d", got, tok.Decimals, abs(got-int64(tok.Decimals)))
	} else {
		r.ok(name, "%s, %d decimals", tok.Address, tok.Decimals)
	}

	// A different emitter (Arc) is a system address with no code, so only its activity
	// can be checked. Silence is a warning, not a failure: a quiet network is legitimate.
	if tok.EventAddress != "" {
		v.checkEmitter(ctx, client, r, tok, head)
	}
}

// checkLogQueries runs a tiny eth_getLogs, the one call the indexer cannot work
// without. Some public RPCs throttle or disable it even though everything else
// answers (Base's public endpoint does), which otherwise only shows up as an
// indexer that quietly falls behind.
func (v *evmVerifier) checkLogQueries(ctx context.Context, client *ethclient.Client, r *report, head uint64) {
	const window = 20
	from := uint64(0)
	if head > window {
		from = head - window
	}
	var addrs []common.Address
	for _, tok := range v.chain.Tokens {
		addrs = append(addrs, common.HexToAddress(tok.EmitterAddress()))
	}
	_, err := client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from), ToBlock: new(big.Int).SetUint64(head),
		Addresses: addrs, Topics: [][]common.Hash{{transferTopic}},
	})
	switch {
	case err == nil:
		r.ok("log queries", "eth_getLogs works")
	case isThrottled(err):
		r.warn("log queries", "eth_getLogs is being throttled (%s): the indexer will fall behind on this endpoint; use a provider URL for production", scrub(errText(err), v.chain))
	default:
		r.fail("log queries", "eth_getLogs failed (%s): the indexer cannot work without it", scrub(errText(err), v.chain))
	}
}

// isThrottled reports rate-limit style errors, which are worth a warning, not a failure.
func isThrottled(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "limit") || strings.Contains(msg, "too many") || strings.Contains(msg, "rate") || strings.Contains(msg, "429")
}

func (v *evmVerifier) checkEmitter(ctx context.Context, client *ethclient.Client, r *report, tok domain.Token, head uint64) {
	name := tokenName(tok) + " events"
	const window = 200
	from := uint64(0)
	if head > window {
		from = head - window
	}
	logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from),
		ToBlock:   new(big.Int).SetUint64(head),
		Addresses: []common.Address{common.HexToAddress(tok.EventAddress)},
		Topics:    [][]common.Hash{{transferTopic}},
	})
	switch {
	case err != nil:
		r.warn(name, "could not read recent logs from the event address: %s", scrub(err.Error(), v.chain))
	case len(logs) == 0:
		r.warn(name, "no Transfer logs from %s in the last %d blocks (a quiet network, or the wrong emitter)", tok.EventAddress, window)
	default:
		r.ok(name, "%d Transfer logs from the emitter in the last %d blocks (%d-decimal amounts, scaled to %d)", len(logs), window, tok.EmitterDecimals(), tok.Decimals)
	}
}

func (v *evmVerifier) checkWebSocket(ctx context.Context, r *report) {
	if v.chain.RPC.WSS == "" {
		r.warn("websocket", "none configured: the indexer will poll, which is slower to notice deposits")
		return
	}
	cctx, cancel := withTimeout(ctx)
	defer cancel()
	ws, err := ethclient.DialContext(cctx, v.chain.RPC.WSS)
	if err != nil {
		r.failErr("websocket", "cannot connect", err)
		return
	}
	defer ws.Close()
	if _, err := ws.BlockNumber(cctx); err != nil {
		r.failErr("websocket", "connected but eth_blockNumber failed", err)
		return
	}
	r.ok("websocket", "connected")
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
