package domain

import "github.com/LoopRail/nora/internal/consts"

// --- Type definitions ---

type NetworkType string
type PermitType string

const (
	EVM   NetworkType = NetworkType(consts.NetworkEVM)
	SVM   NetworkType = NetworkType(consts.NetworkSVM)
	Other NetworkType = NetworkType(consts.NetworkOther)
)

// --- Structs ---

type Token struct {
	Symbol   string     `yaml:"symbol"`
	Address  string     `yaml:"address"`
	Decimals int        `yaml:"decimals"`
	Permit   PermitType `yaml:"permit,omitempty"`
}
