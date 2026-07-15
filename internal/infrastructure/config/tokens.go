package config

import (
	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
)

const (
	PermitEIP2612 domain.PermitType = domain.PermitType(consts.PermitEIP2612)
	PermitNone    domain.PermitType = domain.PermitType(consts.PermitNone)
)

type ChainConfig struct {
	Name          string             `yaml:"-"`
	ChainID       int64              `yaml:"chain_id"`
	RPC           string             `yaml:"rpc"`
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
