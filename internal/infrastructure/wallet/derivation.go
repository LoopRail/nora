package wallet

import (
	"encoding/binary"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/btcsuite/btcutil/hdkeychain"
)

type coinType uint32

const (
	coinTypeEVM    coinType = coinType(consts.CoinTypeEVM)
	coinTypeSolana coinType = coinType(consts.CoinTypeSolana)
)

// BIP44 derivation path: m/44'/60'/0'/0/{index}
// 44'  → BIP44 purpose
// 60'  → ETH coin type (same for all EVM chains)
// 0'   → account
// 0    → external/receiving addresses
// N    → user index
const (
	purpose = hdkeychain.HardenedKeyStart + consts.BIP44Purpose
	account = hdkeychain.HardenedKeyStart + consts.BIP44Account0
	change  = consts.BIP44ChangeExt
)

func CoinType(networkType domain.NetworkType) uint32 {
	switch networkType {
	case domain.EVM:
		return uint32(coinTypeEVM)
	case domain.SVM:
		return uint32(coinTypeSolana)
	default:
		return uint32(coinTypeEVM)
	}
}

func derivationPath(index uint32, networkType domain.NetworkType) []uint32 {
	coinType := CoinType(networkType)

	switch networkType {
	case domain.SVM:
		return []uint32{
			purpose,
			coinType,
			account,
			hdkeychain.HardenedKeyStart + 0,
			hdkeychain.HardenedKeyStart + index,
		}
	default:
		return []uint32{purpose, coinType, account, change, index}
	}
}

func serUint32(n uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, n)
	return b
}
