package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/emperorsixpacks/yamlx"

	"github.com/LoopRail/nora/internal/domain"
)

// The types in this file are the YAML schema of the chain files
// (config/mainnet.yaml, config/testnet.yaml). They are mapped to the plain
// domain types with Domain(); nothing outside this package should depend on
// the YAML shape.

// RPC is a chain's endpoints as written in YAML.
type RPC struct {
	HTTP string `yaml:"http"`
	WSS  string `yaml:"wss"`
}

// TokenConfig is one tracked token as written in YAML.
type TokenConfig struct {
	Symbol        string `yaml:"symbol"`
	Address       string `yaml:"address"`
	Decimals      int    `yaml:"decimals"`
	Permit        string `yaml:"permit,omitempty"`
	EventAddress  string `yaml:"event_address,omitempty"`
	EventDecimals int    `yaml:"event_decimals,omitempty"`
}

// ChainConfig is one chain as written in YAML.
type ChainConfig struct {
	ChainID       int64              `yaml:"chain_id"`
	RPC           RPC                `yaml:"rpc"`
	Confirmations int                `yaml:"confirmations"`
	NetworkType   domain.NetworkType `yaml:"network_type"`
	Tokens        []TokenConfig      `yaml:"tokens"`
}

// Domain maps the YAML shape to the domain type; name is the chain's key in the file.
func (c ChainConfig) Domain(name string) domain.Chain {
	tokens := make([]domain.Token, len(c.Tokens))
	for i, t := range c.Tokens {
		tokens[i] = domain.Token{
			Symbol:        t.Symbol,
			Address:       t.Address,
			Decimals:      t.Decimals,
			Permit:        domain.PermitType(t.Permit),
			EventAddress:  t.EventAddress,
			EventDecimals: t.EventDecimals,
		}
	}
	return domain.Chain{
		Name:          name,
		ChainID:       c.ChainID,
		RPC:           domain.RPC{HTTP: c.RPC.HTTP, WSS: c.RPC.WSS},
		Confirmations: c.Confirmations,
		NetworkType:   c.NetworkType,
		Tokens:        tokens,
	}
}

// TokensConfig is the content of a chain file: chains by name.
type TokensConfig struct {
	Chains map[string]ChainConfig `yaml:",inline"`
}

// Domain maps every chain to its domain type, keyed by name.
func (t TokensConfig) Domain() map[string]domain.Chain {
	out := make(map[string]domain.Chain, len(t.Chains))
	for name, c := range t.Chains {
		out[name] = c.Domain(name)
	}
	return out
}

// LoadChains reads one chain file (e.g. config/mainnet.yaml), resolving ${VAR}
// placeholders and includes relative to the file.
func LoadChains(path string) (*TokensConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	var cfg TokensConfig
	if err := yamlx.Unmarshal(data, &cfg, yamlx.WithBasePath(filepath.Dir(path))); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	return &cfg, nil
}
