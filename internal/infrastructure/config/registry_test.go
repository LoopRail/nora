package config

import (
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
)

const (
	evmUSDC      = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	solMint      = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	stellarUSDCI = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"
)

func evmChain(id int64) ChainConfig {
	return ChainConfig{
		ChainID: id, NetworkType: domain.EVM, Confirmations: 5,
		RPC:    RPC{HTTP: "https://rpc.example", WSS: "wss://rpc.example"},
		Tokens: []domain.Token{{Symbol: "USDC", Address: evmUSDC, Decimals: 6}},
	}
}

func svmChain(id int64) ChainConfig {
	return ChainConfig{
		ChainID: id, NetworkType: domain.SVM, Confirmations: 32,
		RPC:    RPC{HTTP: "https://sol.example"},
		Tokens: []domain.Token{{Symbol: "USDC", Address: solMint, Decimals: 6}},
	}
}

func stellarChain(id int64) ChainConfig {
	return ChainConfig{
		ChainID: id, NetworkType: domain.Stellar, Confirmations: 1,
		RPC:    RPC{HTTP: "https://horizon.example"},
		Tokens: []domain.Token{{Symbol: "USDC", Address: stellarUSDCI, Decimals: 7}},
	}
}

func TestValidateChains_AcceptsAValidRegistry(t *testing.T) {
	err := ValidateChains(map[string]ChainConfig{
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
	mutate := func(c ChainConfig, f func(*ChainConfig)) ChainConfig { f(&c); return c }
	tests := []struct {
		name   string
		chains map[string]ChainConfig
		want   string
	}{
		{"duplicate ids", map[string]ChainConfig{"a": evmChain(1), "b": evmChain(1)}, "already used"},
		{"zero id", map[string]ChainConfig{"a": evmChain(0)}, "must be positive"},
		{"EVM inside reserved range", map[string]ChainConfig{"a": evmChain(800_000_050)}, "reserved for non-EVM"},
		{"solana outside reserved range", map[string]ChainConfig{"a": svmChain(1)}, "must be inside the reserved range"},
		{"stellar outside reserved range", map[string]ChainConfig{"a": stellarChain(42)}, "must be inside the reserved range"},
		{"unknown network", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.NetworkType = "bitcoin" })}, "unsupported network_type"},
		{"bad rpc", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.RPC.HTTP = "nope" })}, "rpc.http"},
		{"no confirmations", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Confirmations = 0 })}, "confirmations"},
		{"no tokens", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Tokens = nil })}, "at least one token"},
		{"bad EVM token", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Tokens[0].Address = "0x123" })}, "not a valid EVM address"},
		{"bad solana mint", map[string]ChainConfig{"a": mutate(svmChain(800_000_001), func(c *ChainConfig) { c.Tokens = []domain.Token{{Symbol: "USDC", Address: "nope", Decimals: 6}} })}, "not a valid Solana mint"},
		{"bad stellar issuer", map[string]ChainConfig{"a": mutate(stellarChain(800_000_101), func(c *ChainConfig) {
			c.Tokens = []domain.Token{{Symbol: "USDC", Address: stellarUSDCI[:55] + "A", Decimals: 7}}
		})}, "not a valid Stellar issuer"},
		{"zero decimals", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Tokens[0].Decimals = 0 })}, "decimals must be positive"},
		{"duplicate symbol", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Tokens = append(c.Tokens, c.Tokens[0]) })}, "listed twice"},
		{"bad event address", map[string]ChainConfig{"a": mutate(evmChain(1), func(c *ChainConfig) { c.Tokens[0].EventAddress = "0xzz" })}, "event_address"},
		{"event fields on solana", map[string]ChainConfig{"a": mutate(svmChain(800_000_001), func(c *ChainConfig) { c.Tokens[0].EventDecimals = 18 })}, "only supported on EVM"},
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
	err := ValidateChains(map[string]ChainConfig{"broken": bad})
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
	chains := map[string]ChainConfig{"z": evmChain(0), "a": evmChain(0), "m": evmChain(0)}
	first := ValidateChains(chains).Error()
	for i := 0; i < 20; i++ {
		if got := ValidateChains(chains).Error(); got != first {
			t.Fatal("error order changes between runs")
		}
	}
}

func TestApplicableMigrations(t *testing.T) {
	// New Solana id configured, old id absent: migrate.
	cfg := TokensConfig{Chains: map[string]ChainConfig{"solana": svmChain(consts.ChainIDSolanaMainnet)}}
	if got := cfg.ApplicableMigrations(); len(got) != 1 || got[0].From != 1 || got[0].To != consts.ChainIDSolanaMainnet {
		t.Errorf("migrations = %+v", got)
	}

	// A deployment that really runs Ethereum mainnet (id 1) must never be touched.
	cfg.Chains["ethereum"] = evmChain(1)
	if got := cfg.ApplicableMigrations(); len(got) != 0 {
		t.Errorf("id 1 in use, but migrations = %+v", got)
	}

	// No Solana mainnet configured: nothing to do.
	other := TokensConfig{Chains: map[string]ChainConfig{"base": evmChain(8453)}}
	if got := other.ApplicableMigrations(); len(got) != 0 {
		t.Errorf("migrations = %+v", got)
	}

	// Same id but wrong network type is not the migrated chain.
	wrong := TokensConfig{Chains: map[string]ChainConfig{"x": evmChain(consts.ChainIDSolanaMainnet)}}
	if got := wrong.ApplicableMigrations(); len(got) != 0 {
		t.Errorf("migrations = %+v", got)
	}
}

func TestLoadConfig_RejectsInvalidRegistry(t *testing.T) {
	path := writeCfg(t, `
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  solana: {chain_id: 1, network_type: svm, rpc: {http: "https://x"}, confirmations: 32, tokens: [{symbol: USDC, address: "`+solMint+`", decimals: 6}]}
indexer: {health_addr: ":1", log_level: info}
storage:
  redis: {redis_addr: "r:1"}
  database: {database_host: d}
`)
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "invalid chain registry") || !strings.Contains(err.Error(), "reserved range") {
		t.Errorf("err = %v", err)
	}
}
