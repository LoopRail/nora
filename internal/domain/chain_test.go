package domain

import (
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/consts"
)

const (
	evmUSDC      = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	solMint      = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	stellarUSDCI = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"
)

func evmChain(id int64) Chain {
	return Chain{
		ChainID: id, NetworkType: EVM, Confirmations: 5,
		RPC:    RPC{HTTP: "https://rpc.example", WSS: "wss://rpc.example"},
		Tokens: []Token{{Symbol: "USDC", Address: evmUSDC, Decimals: 6}},
	}
}

func svmChain(id int64) Chain {
	return Chain{
		ChainID: id, NetworkType: SVM, Confirmations: 32,
		RPC:    RPC{HTTP: "https://sol.example"},
		Tokens: []Token{{Symbol: "USDC", Address: solMint, Decimals: 6}},
	}
}

func stellarChain(id int64) Chain {
	return Chain{
		ChainID: id, NetworkType: Stellar, Confirmations: 1,
		RPC:    RPC{HTTP: "https://horizon.example"},
		Tokens: []Token{{Symbol: "USDC", Address: stellarUSDCI, Decimals: 7}},
	}
}

func TestValidateChains_AcceptsAValidRegistry(t *testing.T) {
	err := ValidateChains(map[string]Chain{
		"base":    evmChain(8453),
		"celo":    evmChain(42220),
		"arc":     evmChain(5042),
		"solana":  svmChain(consts.ChainIDSolanaMainnet),
		"stellar": stellarChain(consts.ChainIDStellarMainnet),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateChains_Rejections(t *testing.T) {
	mutate := func(c Chain, f func(*Chain)) Chain { f(&c); return c }
	tests := []struct {
		name   string
		chains map[string]Chain
		want   string
	}{
		{"duplicate ids", map[string]Chain{"a": evmChain(1), "b": evmChain(1)}, "already used"},
		{"zero id", map[string]Chain{"a": evmChain(0)}, "must be positive"},
		{"EVM inside reserved range", map[string]Chain{"a": evmChain(800_000_050)}, "reserved for non-EVM"},
		{"solana outside reserved range", map[string]Chain{"a": svmChain(1)}, "must be inside the reserved range"},
		{"stellar outside reserved range", map[string]Chain{"a": stellarChain(42)}, "must be inside the reserved range"},
		{"unknown network", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.NetworkType = "bitcoin" })}, "unsupported network_type"},
		{"bad rpc", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.RPC.HTTP = "nope" })}, "rpc.http"},
		{"no confirmations", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Confirmations = 0 })}, "confirmations"},
		{"no tokens", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Tokens = nil })}, "at least one token"},
		{"bad EVM token", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Tokens[0].Address = "0x123" })}, "not a valid EVM address"},
		{"bad solana mint", map[string]Chain{"a": mutate(svmChain(800_000_001), func(c *Chain) { c.Tokens = []Token{{Symbol: "USDC", Address: "nope", Decimals: 6}} })}, "not a valid Solana mint"},
		{"bad stellar issuer", map[string]Chain{"a": mutate(stellarChain(800_000_101), func(c *Chain) {
			c.Tokens = []Token{{Symbol: "USDC", Address: stellarUSDCI[:55] + "A", Decimals: 7}}
		})}, "not a valid Stellar issuer"},
		{"zero decimals", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Tokens[0].Decimals = 0 })}, "decimals must be positive"},
		{"duplicate symbol", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Tokens = append(c.Tokens, c.Tokens[0]) })}, "listed twice"},
		{"bad event address", map[string]Chain{"a": mutate(evmChain(1), func(c *Chain) { c.Tokens[0].EventAddress = "0xzz" })}, "event_address"},
		{"event fields on solana", map[string]Chain{"a": mutate(svmChain(800_000_001), func(c *Chain) { c.Tokens[0].EventDecimals = 18 })}, "only supported on EVM"},
	}
	for _, tt := range tests {
		err := ValidateChains(tt.chains)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tt.name, err, tt.want)
		}
	}
}

func TestValidateChains_ReportsEveryProblemAtOnce(t *testing.T) {
	bad := evmChain(0)
	bad.Confirmations = 0
	bad.Tokens = nil
	err := ValidateChains(map[string]Chain{"broken": bad})
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"chain_id must be positive", "confirmations", "at least one token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestValidateChains_ErrorsAreDeterministic(t *testing.T) {
	chains := map[string]Chain{"z": evmChain(0), "a": evmChain(0), "m": evmChain(0)}
	first := ValidateChains(chains).Error()
	for i := 0; i < 20; i++ {
		if got := ValidateChains(chains).Error(); got != first {
			t.Fatal("error order changes between runs")
		}
	}
}

func TestApplicableMigrations(t *testing.T) {
	// New Solana id configured, old id absent: migrate.
	cfg := map[string]Chain{"solana": svmChain(consts.ChainIDSolanaMainnet)}
	if got := ApplicableMigrations(cfg); len(got) != 1 || got[0].From != 1 || got[0].To != consts.ChainIDSolanaMainnet {
		t.Errorf("migrations = %+v", got)
	}

	// A deployment that really runs Ethereum mainnet (id 1) must never be touched.
	cfg["ethereum"] = evmChain(1)
	if got := ApplicableMigrations(cfg); len(got) != 0 {
		t.Errorf("id 1 in use, but migrations = %+v", got)
	}

	// No Solana mainnet configured: nothing to do.
	other := map[string]Chain{"base": evmChain(8453)}
	if got := ApplicableMigrations(other); len(got) != 0 {
		t.Errorf("migrations = %+v", got)
	}

	// Same id but wrong network type is not the migrated chain.
	wrong := map[string]Chain{"x": evmChain(consts.ChainIDSolanaMainnet)}
	if got := ApplicableMigrations(wrong); len(got) != 0 {
		t.Errorf("migrations = %+v", got)
	}
}

func TestRPCValidate(t *testing.T) {
	tests := []struct {
		name    string
		rpc     RPC
		wantErr bool
	}{
		{"http only", RPC{HTTP: "https://x.example"}, false},
		{"http+wss", RPC{HTTP: "http://x", WSS: "wss://x"}, false},
		{"plain ws allowed", RPC{HTTP: "http://x", WSS: "ws://x"}, false},
		{"missing http", RPC{WSS: "wss://x"}, true},
		{"http without scheme", RPC{HTTP: "x.example"}, true},
		{"ws scheme on http", RPC{HTTP: "wss://x"}, true},
		{"wss without scheme", RPC{HTTP: "http://x", WSS: "x.example"}, true},
	}
	for _, tt := range tests {
		if err := tt.rpc.Validate(); (err != nil) != tt.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}

func TestChainLookups(t *testing.T) {
	chains := map[string]Chain{
		"base": {ChainID: 8453, Tokens: []Token{{Symbol: "USDC", Address: "0xabc"}}},
	}

	chain, name, ok := ChainByID(chains, 8453)
	if !ok || name != "base" || chain.ChainID != 8453 {
		t.Errorf("ChainByID = %+v, %q, %v", chain, name, ok)
	}
	if _, _, ok := ChainByID(chains, 1); ok {
		t.Error("unexpected chain 1")
	}

	c := chains["base"]
	if tok, ok := c.TokenBySymbol("USDC"); !ok || tok.Address != "0xabc" {
		t.Errorf("TokenBySymbol = %+v, %v", tok, ok)
	}
	if _, ok := c.TokenBySymbol("DAI"); ok {
		t.Error("unexpected DAI")
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://eth-mainnet.g.alchemy.com/v2/SECRETKEY", "https://eth-mainnet.g.alchemy.com"},
		{"https://devnet.helius-rpc.com/?api-key=SECRETKEY", "https://devnet.helius-rpc.com"},
		{"wss://user:pass@node.example:8546/ws", "wss://node.example:8546"},
		{"not a url", "<redacted>"},
		{"", "<redacted>"},
	}
	for _, tt := range tests {
		got := RedactURL(tt.in)
		if got != tt.want || strings.Contains(got, "SECRETKEY") || strings.Contains(got, "pass") {
			t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRPCValidateErrorsDoNotEchoCredentials(t *testing.T) {
	err := RPC{HTTP: "ftp://node.example/v2/SECRETKEY"}.Validate()
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("err = %v", err)
	}
	err = RPC{HTTP: "https://ok.example", WSS: "http://node.example/ws/SECRETKEY"}.Validate()
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("err = %v", err)
	}
}
