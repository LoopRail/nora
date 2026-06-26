package tokens

// --- Type definitions ---

type NetworkType string
type PermitType string

const (
	EVM   NetworkType = "evm"
	SVM   NetworkType = "svm"
	Other NetworkType = "other"
)

const (
	PermitEIP2612 PermitType = "eip2612"
	PermitNone    PermitType = ""
)

// --- Structs ---

type Token struct {
	Symbol   string     `yaml:"symbol"`
	Address  string     `yaml:"address"`
	Decimals int        `yaml:"decimals"`
	Permit   PermitType `yaml:"permit,omitempty"`
}

type ChainConfig struct {
	ChainID       int64   `yaml:"chain_id"`
	RPC           string  `yaml:"rpc"`
	Confirmations int     `yaml:"confirmations"`
	Tokens        []Token `yaml:"tokens"`
}

// TokenBySymbol is a convenience lookup
func (c *ChainConfig) TokenBySymbol(symbol string) (*Token, bool) {
	for i := range c.Tokens {
		if c.Tokens[i].Symbol == symbol {
			return &c.Tokens[i], true
		}
	}
	return nil, false
}

type Config struct {
	Chains map[string]ChainConfig `yaml:",inline"`
}

// ChainByID looks up a chain across all EVM chains
func (c *Config) ChainByID(chainID int64) (*ChainConfig, string, bool) {
	for name, chain := range c.Chains {
		if chain.ChainID == chainID {
			ch := chain
			return &ch, name, true
		}
	}
	return nil, "", false
}
