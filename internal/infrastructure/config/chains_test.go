package config

import (
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
)

const (
	evmUSDC      = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	solMint      = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	stellarUSDCI = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"
)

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

func TestChainConfigMapsToTheDomainType(t *testing.T) {
	yaml := ChainConfig{
		ChainID:       5042,
		RPC:           RPC{HTTP: "https://rpc.example", WSS: "wss://rpc.example"},
		Confirmations: 1,
		NetworkType:   domain.EVM,
		Tokens: []TokenConfig{{
			Symbol: "USDC", Address: evmUSDC, Decimals: 6, Permit: "eip2612",
			EventAddress: "0xffffFFFfFFffffffffffffffFfFFFfffFFFfFFfE", EventDecimals: 18,
		}},
	}
	got := yaml.Domain("arc")

	want := domain.Chain{
		Name: "arc", ChainID: 5042, Confirmations: 1, NetworkType: domain.EVM,
		RPC: domain.RPC{HTTP: "https://rpc.example", WSS: "wss://rpc.example"},
		Tokens: []domain.Token{{
			Symbol: "USDC", Address: evmUSDC, Decimals: 6, Permit: domain.PermitEIP2612,
			EventAddress: "0xffffFFFfFFffffffffffffffFfFFFfffFFFfFFfE", EventDecimals: 18,
		}},
	}
	if got.Name != want.Name || got.ChainID != want.ChainID || got.RPC != want.RPC || got.Confirmations != want.Confirmations ||
		got.NetworkType != want.NetworkType || len(got.Tokens) != 1 || got.Tokens[0] != want.Tokens[0] {
		t.Errorf("Domain() = %+v\nwant       %+v", got, want)
	}

	all := TokensConfig{Chains: map[string]ChainConfig{"arc": yaml, "base": {ChainID: 8453}}}.Domain()
	if len(all) != 2 || all["arc"].Name != "arc" || all["base"].Name != "base" {
		t.Errorf("TokensConfig.Domain() = %+v; names must come from the map keys", all)
	}
}

func TestChainsAreValidatedThroughTheDomainRules(t *testing.T) {
	// A config that decodes fine but breaks a domain rule must be rejected at load.
	_, err := LoadConfig(writeCfg(t, ledgerCfg("", "")[:0]+`
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  a: {chain_id: 8453, network_type: evm, rpc: {http: "https://x"}, confirmations: 5, tokens: [{symbol: USDC, address: "`+evmUSDC+`", decimals: 6}]}
  b: {chain_id: 8453, network_type: evm, rpc: {http: "https://x"}, confirmations: 5, tokens: [{symbol: USDC, address: "`+evmUSDC+`", decimals: 6}]}
indexer: {health_addr: ":1", log_level: info}
storage:
  redis: {redis_addr: "r:1"}
  database: {database_host: d}
`))
	if err == nil || !strings.Contains(err.Error(), "already used") {
		t.Errorf("err = %v", err)
	}
}
