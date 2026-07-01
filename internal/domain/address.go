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

func (a Address) Type() NetworkType {
	if len(a) == 0 {
		return EVM
	}

	if len(a) == 42 && a[0:2] == "0x" {
		return EVM
	}

	if len(a) == 44 && a[0:2] == "3" {
		return SVM
	}

	return EVM
}

func AddressFromEVM(addr common.Address) Address {
	return Address(addr.Hex())
}

func AddressFromSVM(pub ed25519.PublicKey) Address {
	return Address(base58.Encode(pub))
}

func PrivateKeyFromEVM(key *ecdsa.PrivateKey) (PrivateKey, error) {
	keyBytes, err := key.Bytes()
	if err != nil {
		return PrivateKey(""), err
	}
	return PrivateKey(hex.EncodeToString(keyBytes)), nil
}
func PrivateKeyFromSVM(key ed25519.PrivateKey) PrivateKey {
	return PrivateKey(base58.Encode(key))
}
