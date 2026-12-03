package main

import (
	"context"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/ports"
)

// verify runs the real verifier against a chain definition and indexes the
// results by check name.
func verify(t *testing.T, chain domain.Chain) map[string]ports.Check {
	t.Helper()
	v, err := blockchain.NewVerifier(chain)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ports.Check{}
	for _, c := range v.Verify(context.Background()) {
		out[c.Name] = c
	}
	return out
}

func anvilChain(d *devChain, tokens []domain.Token) domain.Chain {
	return domain.Chain{
		Name: "anvil", ChainID: anvilChainID, NetworkType: domain.EVM, Confirmations: 1,
		RPC:    domain.RPC{HTTP: d.HTTPURL, WSS: d.WSURL},
		Tokens: tokens,
	}
}

func want(t *testing.T, got map[string]ports.Check, name string, status ports.CheckStatus, detail string) {
	t.Helper()
	c, ok := got[name]
	switch {
	case !ok:
		t.Errorf("no %q check; got %v", name, keys(got))
	case c.Status != status:
		t.Errorf("%s: status %s (%s), want %s", name, c.Status, c.Detail, status)
	case detail != "" && !strings.Contains(c.Detail, detail):
		t.Errorf("%s: detail %q should mention %q", name, c.Detail, detail)
	}
}

func keys(m map[string]ports.Check) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestVerifyEVM_AHealthyChainPasses(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	got := verify(t, anvilChain(d, usdcToken(tk.Addr)))

	want(t, got, "chain id", ports.CheckOK, "31337")
	want(t, got, "head", ports.CheckOK, "block")
	want(t, got, "token USDC", ports.CheckOK, "6 decimals")
	want(t, got, "websocket", ports.CheckOK, "connected")
	for name, c := range got {
		if c.Status == ports.CheckFail {
			t.Errorf("unexpected failure %s: %s", name, c.Detail)
		}
	}
}

func TestVerifyEVM_CatchesEachKindOfMisconfiguration(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	emitter := d.deploy(devKeys[0], emitterBin)

	tests := []struct {
		name   string
		mutate func(*domain.Chain)
		check  string
		status ports.CheckStatus
		detail string
	}{
		{"wrong decimals", func(c *domain.Chain) { c.Tokens[0].Decimals = 18 }, "token USDC decimals", ports.CheckFail, "every amount would be off"},
		{"wrong chain id", func(c *domain.Chain) { c.ChainID = 1 }, "chain id", ports.CheckFail, "different network"},
		{"no contract at the address", func(c *domain.Chain) { c.Tokens[0].Address = addrOf(devKeys[3]).Hex() }, "token USDC", ports.CheckFail, "no contract"},
		{"a contract that is not an ERC-20", func(c *domain.Chain) { c.Tokens[0].Address = emitter.Hex() }, "token USDC decimals", ports.CheckFail, "ERC-20"},
		{"WebSocket endpoint down", func(c *domain.Chain) { c.RPC.WSS = "ws://127.0.0.1:1" }, "websocket", ports.CheckFail, "cannot connect"},
		{"no WebSocket configured", func(c *domain.Chain) { c.RPC.WSS = "" }, "websocket", ports.CheckWarn, "poll"},
		{"emitter that never logs", func(c *domain.Chain) { c.Tokens[0].EventAddress = emitter.Hex(); c.Tokens[0].EventDecimals = 18 }, "token USDC events", ports.CheckWarn, "no Transfer logs"},
	}
	for _, tt := range tests {
		chain := anvilChain(d, usdcToken(tk.Addr))
		chain.Tokens = append([]domain.Token(nil), chain.Tokens...)
		tt.mutate(&chain)
		t.Run(tt.name, func(t *testing.T) { want(t, verify(t, chain), tt.check, tt.status, tt.detail) })
	}
}

func TestVerifyEVM_AnActiveEmitterIsRecognised(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	emitter := d.deploy(devKeys[0], emitterBin)
	data, _ := d.emitAB.Pack("fire", addrOf(devKeys[1]), addrOf(devKeys[2]), bigOneUSDC18())
	d.send(devKeys[0], &emitter, data, false)

	chain := anvilChain(d, []domain.Token{{Symbol: "USDC", Address: tk.Addr.Hex(), Decimals: 6, EventAddress: emitter.Hex(), EventDecimals: 18}})
	want(t, verify(t, chain), "token USDC events", ports.CheckOK, "18-decimal")
}

func TestVerifyEVM_DeadRPCReportsOnlyTheRPCFailure(t *testing.T) {
	chain := domain.Chain{ChainID: 1, NetworkType: domain.EVM, RPC: domain.RPC{HTTP: "http://127.0.0.1:1/v2/SECRETKEY"},
		Tokens: []domain.Token{{Symbol: "USDC", Address: common.Address{1}.Hex(), Decimals: 6}}}
	got := verify(t, chain)
	if len(got) != 1 {
		t.Fatalf("with no RPC nothing else is meaningful, got %v", keys(got))
	}
	for _, c := range got {
		if c.Status != ports.CheckFail || strings.Contains(c.Detail, "SECRETKEY") {
			t.Errorf("check = %+v; it must fail without leaking the URL's API key", c)
		}
	}
}
