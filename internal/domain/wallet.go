package domain

import (
	"crypto/ecdsa"

	"github.com/ethereum/go-ethereum/common"
)

// DerivedWallet is a deposit address derived from the HD master key.
// The private key is only loaded in memory when needed for permit signing.
// Never persisted to DB — only Index and Address are stored.
type DerivedWallet struct {
	Index      uint32
	Address    Address
	PrivateKey PrivateKey
}

// PoolWallet is the omnibus wallet that holds all user funds.
// Loaded from a raw private key stored in Vault/KMS.
// Pays gas for all sweeps and outgoing transfers.
type PoolWallet struct {
	Address    common.Address
	PrivateKey *ecdsa.PrivateKey
}
