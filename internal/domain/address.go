package domain

import (
	"crypto/ecdsa"
	"encoding/hex"

	"crypto/ed25519"

	"github.com/btcsuite/btcutil/base58"
	"github.com/ethereum/go-ethereum/common"
)

type Address string
type PrivateKey string

// Type infers the network an address belongs to. Anything unrecognised falls
// back to EVM.
func (a Address) Type() NetworkType {
	str := string(a)
	switch {
	case common.IsHexAddress(str) && len(str) == 42 && str[0:2] == "0x":
		return EVM
	case IsStellarAccount(str) || IsStellarMuxed(str):
		return Stellar
	case IsSolanaAddress(str):
		return SVM
	}
	return EVM
}

// IsSolanaAddress reports whether s is base58 for exactly 32 bytes.
func IsSolanaAddress(s string) bool {
	if len(s) < 32 || len(s) > 44 {
		return false
	}
	return len(base58.Decode(s)) == 32
}

func AddressFromEVM(addr common.Address) Address {
	return Address(addr.Hex())
}

func AddressFromSVM(pub ed25519.PublicKey) Address {
	return Address(base58.Encode(pub))
}

func PrivateKeyFromEVM(key *ecdsa.PrivateKey) PrivateKey {
	d := key.D.Bytes()
	padded := make([]byte, (key.PublicKey.Curve.Params().BitSize+7)/8)
	copy(padded[len(padded)-len(d):], d)
	return PrivateKey(hex.EncodeToString(padded))
}

func PrivateKeyFromSVM(key ed25519.PrivateKey) PrivateKey {
	return PrivateKey(base58.Encode(key))
}
