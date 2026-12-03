package blockchain

import (
	"context"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/ws"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

type svmVerifier struct{ chain domain.Chain }

func (v *svmVerifier) Verify(ctx context.Context) []ports.Check {
	r := &report{chain: v.chain}

	cctx, cancel := withTimeout(ctx)
	defer cancel()
	client := rpc.New(v.chain.RPC.HTTP)

	slot, err := client.GetSlot(cctx, rpc.CommitmentConfirmed)
	if err != nil {
		r.failErr("rpc", "getSlot failed", err)
		return r.checks
	}
	r.ok("head", "slot %d", slot)

	// Solana has no chain id in its RPC; the genesis hash is its identity. Report it
	// so a devnet endpoint configured as mainnet (or the reverse) is visible.
	genesis, err := client.GetGenesisHash(cctx)
	want, known := domain.SolanaGenesis(v.chain.ChainID)
	switch {
	case err != nil:
		r.failErr("cluster", "getGenesisHash failed", err)
	case !known:
		r.warn("cluster", "chain id %d has no known cluster; the node's genesis hash is %s", v.chain.ChainID, genesis)
	case genesis.String() != want:
		r.fail("cluster", "this RPC is a different Solana cluster than chain id %d (genesis %s, expected %s): devnet and mainnet cannot be mixed up", v.chain.ChainID, genesis, want)
	default:
		r.ok("cluster", "genesis %s", genesis)
	}

	for _, tok := range v.chain.Tokens {
		v.checkToken(cctx, client, r, tok)
	}

	v.checkWebSocket(ctx, r)
	return r.checks
}

func (v *svmVerifier) checkToken(ctx context.Context, client *rpc.Client, r *report, tok domain.Token) {
	name := tokenName(tok)
	mint, err := solana.PublicKeyFromBase58(tok.Address)
	if err != nil {
		r.fail(name, "%q is not a valid Solana address", tok.Address)
		return
	}

	acct, err := client.GetAccountInfo(ctx, mint)
	switch {
	case err != nil:
		r.fail(name, "no mint account at %s on this cluster: wrong mint or wrong network (%s)", tok.Address, scrub(errText(err), v.chain))
		return
	case acct == nil || acct.Value == nil:
		r.fail(name, "no account at %s on this cluster: wrong mint or wrong network", tok.Address)
		return
	}

	// The listeners understand the classic SPL Token program only.
	switch acct.Value.Owner {
	case solana.TokenProgramID:
	case solana.Token2022ProgramID:
		r.fail(name, "this mint belongs to the Token-2022 program, which nora does not index (transfers use different instructions and token accounts)")
		return
	default:
		r.fail(name, "the account at %s is owned by %s, not a token program: this is not a token mint", tok.Address, acct.Value.Owner)
		return
	}

	supply, err := client.GetTokenSupply(ctx, mint, rpc.CommitmentConfirmed)
	switch {
	case err != nil:
		r.failErr(name+" decimals", "getTokenSupply failed", err)
	case int(supply.Value.Decimals) != tok.Decimals:
		r.fail(name+" decimals", "the mint says %d decimals but the config says %d: every amount would be off by 10^%d", supply.Value.Decimals, tok.Decimals, abs(int64(supply.Value.Decimals)-int64(tok.Decimals)))
	default:
		r.ok(name, "%s, %d decimals", tok.Address, tok.Decimals)
	}
}

func (v *svmVerifier) checkWebSocket(ctx context.Context, r *report) {
	if v.chain.RPC.WSS == "" {
		r.warn("websocket", "none configured: the indexer will poll, which costs many more RPC calls")
		return
	}
	cctx, cancel := withTimeout(ctx)
	defer cancel()
	c, err := ws.Connect(cctx, v.chain.RPC.WSS)
	if err != nil {
		r.failErr("websocket", "cannot connect", err)
		return
	}
	c.Close()
	r.ok("websocket", "connected")
}
