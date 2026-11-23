package domain

import (
	"math/big"

	"github.com/LoopRail/nora/internal/consts"
)

// --- Type definitions ---

type NetworkType string
type PermitType string

const (
	EVM     NetworkType = NetworkType(consts.NetworkEVM)
	SVM     NetworkType = NetworkType(consts.NetworkSVM)
	Stellar NetworkType = NetworkType(consts.NetworkStellar)
	Other   NetworkType = NetworkType(consts.NetworkOther)
)

// --- Structs ---

// Token describes one tracked asset on a chain.
//
// Address is the asset identifier: the ERC-20 contract on EVM, the mint on
// Solana and the issuer account on Stellar.
//
// Some chains emit transfer events from a different contract than the token
// itself or at a different precision (Arc logs every USDC movement from a
// system emitter at 18 decimals while the ERC-20 interface uses 6). EventAddress
// and EventDecimals describe that; both default to Address and Decimals.
type Token struct {
	Symbol        string     `yaml:"symbol"`
	Address       string     `yaml:"address"`
	Decimals      int        `yaml:"decimals"`
	Permit        PermitType `yaml:"permit,omitempty"`
	EventAddress  string     `yaml:"event_address,omitempty"`
	EventDecimals int        `yaml:"event_decimals,omitempty"`
}

// EmitterAddress returns the contract whose logs carry this token's transfers.
func (t Token) EmitterAddress() string {
	if t.EventAddress != "" {
		return t.EventAddress
	}
	return t.Address
}

// EmitterDecimals returns the precision of amounts in the emitted events.
func (t Token) EmitterDecimals() int {
	if t.EventDecimals != 0 {
		return t.EventDecimals
	}
	return t.Decimals
}

// ScaleEventAmount converts an amount in event precision to token base units,
// truncating anything finer than the token supports.
func (t Token) ScaleEventAmount(v *big.Int) *big.Int {
	diff := t.EmitterDecimals() - t.Decimals
	out := new(big.Int).Set(v)
	switch {
	case diff > 0:
		out.Quo(out, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(diff)), nil))
	case diff < 0:
		out.Mul(out, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-diff)), nil))
	}
	return out
}
