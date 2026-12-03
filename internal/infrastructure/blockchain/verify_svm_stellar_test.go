package blockchain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gagliardetto/solana-go"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

func runVerify(t *testing.T, chain domain.Chain) map[string]ports.Check {
	t.Helper()
	v, err := NewVerifier(chain)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ports.Check{}
	for _, c := range v.Verify(context.Background()) {
		out[c.Name] = c
	}
	return out
}

func expect(t *testing.T, got map[string]ports.Check, name string, status ports.CheckStatus, detail string) {
	t.Helper()
	c, ok := got[name]
	switch {
	case !ok:
		t.Errorf("no %q check", name)
	case c.Status != status:
		t.Errorf("%s: %s (%s), want %s", name, c.Status, c.Detail, status)
	case detail != "" && !strings.Contains(c.Detail, detail):
		t.Errorf("%s: %q should mention %q", name, c.Detail, detail)
	}
}

// --- Solana -----------------------------------------------------------------

type solanaNode struct {
	genesis  string
	owner    string
	decimals int
	missing  bool
}

func (n *solanaNode) serve(t *testing.T) *mockSolana {
	m := newMockSolana(t)
	m.handle("getSlot", func([]json.RawMessage) (any, error) { return 1000, nil })
	m.handle("getGenesisHash", func([]json.RawMessage) (any, error) { return n.genesis, nil })
	m.handle("getAccountInfo", func([]json.RawMessage) (any, error) {
		if n.missing {
			return withCtx(nil), nil
		}
		return withCtx(map[string]any{"data": []any{"", "base64"}, "executable": false, "lamports": 1, "owner": n.owner, "rentEpoch": 0, "space": 82}), nil
	})
	m.handle("getTokenSupply", func([]json.RawMessage) (any, error) {
		return withCtx(map[string]any{"amount": "1000", "decimals": n.decimals, "uiAmount": 0.001, "uiAmountString": "0.001"}), nil
	})
	return m
}

func solChain(url string, id int64) domain.Chain {
	return domain.Chain{
		Name: "sol", ChainID: id, NetworkType: domain.SVM, RPC: domain.RPC{HTTP: url},
		Tokens: []domain.Token{{Symbol: "USDC", Address: usdcMint, Decimals: 6}},
	}
}

func TestVerifySVM_HealthyDevnet(t *testing.T) {
	n := &solanaNode{genesis: consts.SolanaGenesisDevnet, owner: solana.TokenProgramID.String(), decimals: 6}
	got := runVerify(t, solChain(n.serve(t).srv.URL, consts.ChainIDSolanaDevnet))
	expect(t, got, "head", ports.CheckOK, "slot 1000")
	expect(t, got, "cluster", ports.CheckOK, consts.SolanaGenesisDevnet)
	expect(t, got, "token USDC", ports.CheckOK, "6 decimals")
	expect(t, got, "websocket", ports.CheckWarn, "poll")
}

func TestVerifySVM_CatchesMisconfiguration(t *testing.T) {
	base := solanaNode{genesis: consts.SolanaGenesisDevnet, owner: solana.TokenProgramID.String(), decimals: 6}
	tests := []struct {
		name   string
		mod    func(*solanaNode)
		id     int64
		check  string
		status ports.CheckStatus
		detail string
	}{
		{"a mainnet endpoint configured as devnet", func(n *solanaNode) { n.genesis = consts.SolanaGenesisMainnet }, consts.ChainIDSolanaDevnet, "cluster", ports.CheckFail, "different Solana cluster"},
		{"a devnet endpoint configured as mainnet", func(n *solanaNode) {}, consts.ChainIDSolanaMainnet, "cluster", ports.CheckFail, "different Solana cluster"},
		{"wrong decimals", func(n *solanaNode) { n.decimals = 9 }, consts.ChainIDSolanaDevnet, "token USDC decimals", ports.CheckFail, "every amount would be off"},
		{"the mint does not exist here", func(n *solanaNode) { n.missing = true }, consts.ChainIDSolanaDevnet, "token USDC", ports.CheckFail, "wrong mint or wrong network"},
		{"Token-2022 mint is unsupported", func(n *solanaNode) { n.owner = solana.Token2022ProgramID.String() }, consts.ChainIDSolanaDevnet, "token USDC", ports.CheckFail, "Token-2022"},
		{"the account is not a token mint", func(n *solanaNode) { n.owner = solana.SystemProgramID.String() }, consts.ChainIDSolanaDevnet, "token USDC", ports.CheckFail, "not a token mint"},
	}
	for _, tt := range tests {
		n := base
		tt.mod(&n)
		t.Run(tt.name, func(t *testing.T) {
			expect(t, runVerify(t, solChain(n.serve(t).srv.URL, tt.id)), tt.check, tt.status, tt.detail)
		})
	}
}

func TestVerifySVM_InvalidMintAddressAndDeadRPC(t *testing.T) {
	n := &solanaNode{genesis: consts.SolanaGenesisDevnet, owner: solana.TokenProgramID.String(), decimals: 6}
	chain := solChain(n.serve(t).srv.URL, consts.ChainIDSolanaDevnet)
	chain.Tokens[0].Address = "not-a-mint"
	expect(t, runVerify(t, chain), "token USDC", ports.CheckFail, "not a valid Solana address")

	dead := solChain("http://127.0.0.1:1/?api-key=SECRETKEY", consts.ChainIDSolanaDevnet)
	got := runVerify(t, dead)
	if len(got) != 1 || got["rpc"].Status != ports.CheckFail || strings.Contains(got["rpc"].Detail, "SECRETKEY") {
		t.Errorf("dead rpc = %+v", got)
	}
}

func TestVerifySVM_AWebSocketThatCannotConnectFails(t *testing.T) {
	n := &solanaNode{genesis: consts.SolanaGenesisDevnet, owner: solana.TokenProgramID.String(), decimals: 6}
	chain := solChain(n.serve(t).srv.URL, consts.ChainIDSolanaDevnet)
	chain.RPC.WSS = "ws://127.0.0.1:1"
	expect(t, runVerify(t, chain), "websocket", ports.CheckFail, "cannot connect")
}

// --- Stellar ----------------------------------------------------------------

type horizonNode struct {
	passphrase string
	assets     int // number of asset records to return
	holders    int
}

func (n *horizonNode) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_ = json.NewEncoder(w).Encode(map[string]any{"network_passphrase": n.passphrase, "core_latest_ledger": 6039497, "history_latest_ledger": 6039497})
		case "/assets":
			recs := []any{}
			for i := 0; i < n.assets; i++ {
				// the current Horizon shape: no num_accounts, holders under accounts.authorized
				recs = append(recs, map[string]any{"asset_code": r.URL.Query().Get("asset_code"), "accounts": map[string]any{"authorized": n.holders}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"_embedded": map[string]any{"records": recs}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func stellarChainFor(url string, id int64) domain.Chain {
	return domain.Chain{
		Name: "stellar", ChainID: id, NetworkType: domain.Stellar, RPC: domain.RPC{HTTP: url},
		Tokens: []domain.Token{{Symbol: "USDC", Address: "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5", Decimals: 7}},
	}
}

func TestVerifyStellar_Healthy(t *testing.T) {
	n := &horizonNode{passphrase: consts.StellarPassphraseTestnet, assets: 1, holders: 166986}
	got := runVerify(t, stellarChainFor(n.serve(t).URL, consts.ChainIDStellarTestnet))
	expect(t, got, "head", ports.CheckOK, "ledger 6039497")
	expect(t, got, "network", ports.CheckOK, "Test SDF")
	expect(t, got, "token USDC", ports.CheckOK, "166986 holders") // regression: used to read a removed field and say 0
}

func TestVerifyStellar_CatchesMisconfiguration(t *testing.T) {
	good := horizonNode{passphrase: consts.StellarPassphraseTestnet, assets: 1, holders: 5}
	tests := []struct {
		name   string
		mod    func(*horizonNode, *domain.Chain)
		check  string
		status ports.CheckStatus
		detail string
	}{
		{"a mainnet Horizon for a testnet chain id", func(n *horizonNode, c *domain.Chain) { n.passphrase = consts.StellarPassphraseMainnet }, "network", ports.CheckFail, "expects"},
		{"a testnet id on a mainnet chain", func(n *horizonNode, c *domain.Chain) { c.ChainID = consts.ChainIDStellarMainnet }, "network", ports.CheckFail, "expects"},
		{"the asset does not exist for that issuer", func(n *horizonNode, c *domain.Chain) { n.assets = 0 }, "token USDC", ports.CheckFail, "wrong issuer or wrong network"},
		{"wrong decimals", func(n *horizonNode, c *domain.Chain) { c.Tokens[0].Decimals = 6 }, "token USDC decimals", ports.CheckFail, "7 decimal places"},
		{"issuer is not a valid account", func(n *horizonNode, c *domain.Chain) { c.Tokens[0].Address = "GNOTAVALIDKEY" }, "token USDC", ports.CheckFail, "not a valid Stellar issuer"},
		{"an unknown chain id only warns", func(n *horizonNode, c *domain.Chain) { c.ChainID = 800000150 }, "network", ports.CheckWarn, "no known passphrase"},
		{"a configured wss is reported as unused", func(n *horizonNode, c *domain.Chain) { c.RPC.WSS = "wss://x" }, "websocket", ports.CheckWarn, "polls Horizon"},
	}
	for _, tt := range tests {
		n := good
		chain := stellarChainFor("", consts.ChainIDStellarTestnet)
		chain.Tokens = append([]domain.Token(nil), chain.Tokens...)
		tt.mod(&n, &chain)
		chain.RPC.HTTP = n.serve(t).URL
		t.Run(tt.name, func(t *testing.T) { expect(t, runVerify(t, chain), tt.check, tt.status, tt.detail) })
	}
}

func TestVerifyStellar_UnreachableHorizonReportsOnlyThat(t *testing.T) {
	got := runVerify(t, stellarChainFor("http://127.0.0.1:1/?key=SECRETKEY", consts.ChainIDStellarTestnet))
	if len(got) != 1 || got["rpc"].Status != ports.CheckFail || strings.Contains(got["rpc"].Detail, "SECRETKEY") {
		t.Errorf("got %+v", got)
	}
}

func TestNewVerifier_RejectsUnknownNetworks(t *testing.T) {
	if v, err := NewVerifier(domain.Chain{NetworkType: "bitcoin"}); err == nil || v != nil {
		t.Errorf("got %v, %v", v, err)
	}
}

// --- EVM: throttled or disabled log queries -----------------------------------------

func evmNodeWithLogs(t *testing.T, logsErr string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "eth_chainId":
			resp["result"] = "0x1"
		case "eth_blockNumber":
			resp["result"] = "0x64"
		case "eth_getCode":
			resp["result"] = "0x6080"
		case "eth_call":
			resp["result"] = "0x" + strings.Repeat("0", 63) + "6"
		case "eth_getLogs":
			if logsErr != "" {
				resp["error"] = map[string]any{"code": -32011, "message": logsErr}
			} else {
				resp["result"] = []any{}
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func evmChainAt(url string) domain.Chain {
	return domain.Chain{
		ChainID: 1, NetworkType: domain.EVM, RPC: domain.RPC{HTTP: url},
		Tokens: []domain.Token{{Symbol: "USDC", Address: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", Decimals: 6}},
	}
}

func TestVerifyEVM_LogQueries(t *testing.T) {
	expect(t, runVerify(t, evmChainAt(evmNodeWithLogs(t, ""))), "log queries", ports.CheckOK, "works")
	// Base's public RPC answers everything except this, with exactly this error.
	expect(t, runVerify(t, evmChainAt(evmNodeWithLogs(t, "request limit reached"))), "log queries", ports.CheckWarn, "throttled")
	expect(t, runVerify(t, evmChainAt(evmNodeWithLogs(t, "method eth_getLogs is not available"))), "log queries", ports.CheckFail, "cannot work without it")
}
