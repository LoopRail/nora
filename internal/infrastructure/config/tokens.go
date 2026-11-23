package config

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
)

const (
	PermitEIP2612 domain.PermitType = domain.PermitType(consts.PermitEIP2612)
	PermitNone    domain.PermitType = domain.PermitType(consts.PermitNone)
)

type RPC struct {
	HTTP string `yaml:"http"`
	WSS  string `yaml:"wss"`
}

func (r RPC) Validate() error {
	if r.HTTP == "" {
		return fmt.Errorf("rpc.http is required")
	}
	if !strings.HasPrefix(r.HTTP, "http://") && !strings.HasPrefix(r.HTTP, "https://") {
		return fmt.Errorf("rpc.http must be a full URL (http:// or https://), got %s", RedactURL(r.HTTP))
	}
	if r.WSS != "" && !strings.HasPrefix(r.WSS, "ws://") && !strings.HasPrefix(r.WSS, "wss://") {
		return fmt.Errorf("rpc.wss must be a full URL (ws:// or wss://), got %s", RedactURL(r.WSS))
	}
	return nil
}

// RedactURL reduces an endpoint to scheme://host so it can be logged or put in
// an error. RPC URLs routinely carry API keys in the path or query string.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<redacted>"
	}
	return u.Scheme + "://" + u.Host
}

type ChainConfig struct {
	Name          string             `yaml:"-"`
	ChainID       int64              `yaml:"chain_id"`
	RPC           RPC                `yaml:"rpc"`
	Confirmations int                `yaml:"confirmations"`
	NetworkType   domain.NetworkType `yaml:"network_type"`
	Tokens        []domain.Token     `yaml:"tokens"`
}

// TokenBySymbol is a convenience lookup
func (c *ChainConfig) TokenBySymbol(symbol string) (*domain.Token, bool) {
	for i := range c.Tokens {
		if c.Tokens[i].Symbol == symbol {
			return &c.Tokens[i], true
		}
	}
	return nil, false
}

type TokensConfig struct {
	Chains map[string]ChainConfig `yaml:",inline"`
}

// ChainByID looks up a chain across all EVM chains
func (c *TokensConfig) ChainByID(chainID int64) (*ChainConfig, string, bool) {
	for name, chain := range c.Chains {
		if chain.ChainID == chainID {
			ch := chain
			return &ch, name, true
		}
	}
	return nil, "", false
}
