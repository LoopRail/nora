package tokens_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/gagliardetto/solana-go"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/pkg/tokens"
)

// helper — writes content to a temp file, returns path
func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "config-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestLoad_ValidConfig(t *testing.T) {
	path := writeTempConfig(t, `
base:
  chain_id: 8453
  network_type: evm
  rpc:
    http: "https://mainnet.base.org"
  confirmations: 5
  tokens:
    - symbol: USDC
      address: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
      decimals: 6
      permit: eip2612
`)

	cfg, err := tokens.Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	chain, ok := cfg.Chains["base"]
	if !ok {
		t.Fatal("expected 'base' key in config")
	}
	if chain.ChainID != 8453 {
		t.Errorf("chain_id: got %d, want 8453", chain.ChainID)
	}
	if chain.Confirmations != 5 {
		t.Errorf("confirmations: got %d, want 5", chain.Confirmations)
	}
	if len(chain.Tokens) != 1 {
		t.Fatalf("tokens len: got %d, want 1", len(chain.Tokens))
	}

	tok := chain.Tokens[0]
	if tok.Symbol != "USDC" {
		t.Errorf("symbol: got %q, want USDC", tok.Symbol)
	}
	if tok.Decimals != 6 {
		t.Errorf("decimals: got %d, want 6", tok.Decimals)
	}
	if tok.Permit != config.PermitEIP2612 {
		t.Errorf("permit: got %q, want %q", tok.Permit, config.PermitEIP2612)
	}
}

func TestLoad_FileNotFound(t *testing.T) {
	_, err := tokens.Load("/nonexistent/config.yaml")
	if err == nil {
		t.Fatal("expected error for missing file, got nil")
	}
}

func TestLoad_InvalidYAML(t *testing.T) {
	path := writeTempConfig(t, `{ not: [valid yaml`)
	_, err := tokens.Load(path)
	if err == nil {
		t.Fatal("expected error for malformed YAML, got nil")
	}
}

func TestLoad_MultipleChains(t *testing.T) {
	path := writeTempConfig(t, `
base:
  chain_id: 8453
  network_type: evm
  rpc:
    http: "https://mainnet.base.org"
  confirmations: 5
  tokens: []
arbitrum:
  chain_id: 42161
  network_type: evm
  rpc:
    http: "https://arb1.arbitrum.io/rpc"
  confirmations: 12
  tokens: []
`)

	cfg, err := tokens.Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Chains) != 2 {
		t.Errorf("chains: got %d, want 2", len(cfg.Chains))
	}
	if _, ok := cfg.Chains["arbitrum"]; !ok {
		t.Error("expected 'arbitrum' key in config")
	}
}

func TestLoad_TokenBySymbol(t *testing.T) {
	path := writeTempConfig(t, `
base:
  chain_id: 8453
  network_type: evm
  rpc:
    http: "https://mainnet.base.org"
  confirmations: 5
  tokens:
    - symbol: USDC
      address: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
      decimals: 6
`)

	cfg, err := tokens.Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	chain := cfg.Chains["base"]

	tok, ok := chain.TokenBySymbol("USDC")
	if !ok {
		t.Fatal("expected USDC, not found")
	}
	if tok.Address != "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913" {
		t.Errorf("address mismatch: got %q", tok.Address)
	}

	_, ok = chain.TokenBySymbol("USDT")
	if ok {
		t.Error("expected USDT not found, got true")
	}
}

// The chain files we ship must parse and hold sane addresses. Secrets in
// `${VAR:?}` placeholders are stubbed.
func TestShippedChainConfigs(t *testing.T) {
	for _, f := range []string{"mainnet.yaml", "testnet.yaml"} {
		path := filepath.Join("..", "..", "config", f)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\$\{([A-Z_]+):\?`).FindAllStringSubmatch(string(raw), -1) {
			t.Setenv(m[1], "test-key")
		}

		cfg, err := tokens.Load(path)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		seenIDs := map[int64]string{}
		for name, ch := range cfg.Chains {
			if other, dup := seenIDs[ch.ChainID]; dup {
				t.Errorf("%s: chain id %d used by %s and %s", f, ch.ChainID, other, name)
			}
			seenIDs[ch.ChainID] = name

			if err := ch.RPC.Validate(); err != nil {
				t.Errorf("%s/%s: %v", f, name, err)
			}
			if ch.Confirmations <= 0 {
				t.Errorf("%s/%s: confirmations must be positive", f, name)
			}
			for _, tok := range ch.Tokens {
				switch ch.NetworkType {
				case domain.EVM:
					if !common.IsHexAddress(tok.Address) {
						t.Errorf("%s/%s: bad EVM token address %q", f, name, tok.Address)
					}
				case domain.SVM:
					if _, err := solana.PublicKeyFromBase58(tok.Address); err != nil {
						t.Errorf("%s/%s: bad SVM mint %q: %v", f, name, tok.Address, err)
					}
				default:
					t.Errorf("%s/%s: unknown network type %q", f, name, ch.NetworkType)
				}
				if tok.Decimals == 0 {
					t.Errorf("%s/%s: token %s has no decimals", f, name, tok.Symbol)
				}
			}
		}
	}
}
