package wallet

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha512"
	"fmt"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcutil/hdkeychain"
	"github.com/ethereum/go-ethereum/crypto"
	bip39 "github.com/tyler-smith/go-bip39"
)

// HD holds the master extended key derived from the mnemonic.
// Loaded once at startup from Vault/KMS. Never written to disk.
type HD struct {
	master *hdkeychain.ExtendedKey
	seed   []byte
}

func (hd *HD) deriveEVM(index uint32, networkType domain.NetworkType) (*domain.DerivedWallet, error) {
	path := derivationPath(index, networkType)

	key := hd.master
	for _, child := range path {
		var err error
		key, err = key.Child(child)
		if err != nil {
			return nil, fmt.Errorf("wallet: derivation failed at index %d: %w", child, err)
		}
	}

	ecPrivKey, err := key.ECPrivKey()
	if err != nil {
		return nil, fmt.Errorf("wallet: failed to extract private key: %w", err)
	}

	privKey := ecPrivKey.ToECDSA()
	address := crypto.PubkeyToAddress(privKey.PublicKey)
	prKey := domain.PrivateKeyFromEVM(privKey)

	return &domain.DerivedWallet{
		Index:      index,
		Address:    domain.AddressFromEVM(address),
		PrivateKey: prKey,
	}, nil
}

func (hd *HD) deriveSVM(index uint32, networkType domain.NetworkType) (*domain.DerivedWallet, error) {
	path := derivationPath(index, networkType)

	mac := hmac.New(sha512.New, []byte("ed25519 seed"))
	mac.Write(hd.seed)
	I := mac.Sum(nil)

	key, chainCode := I[:32], I[32:]

	for _, segment := range path {
		mac = hmac.New(sha512.New, chainCode)
		mac.Write(append([]byte{0x00}, append(key, serUint32(segment)...)...))
		I = mac.Sum(nil)
		key, chainCode = I[:32], I[32:]
	}

	privKey := ed25519.NewKeyFromSeed(key)
	pub := privKey.Public().(ed25519.PublicKey)

	return &domain.DerivedWallet{
		Index:      index,
		Address:    domain.AddressFromSVM(pub),
		PrivateKey: domain.PrivateKeyFromSVM(privKey),
	}, nil
}

// MaxIndex is the highest account index that can be derived. From 2^31 up, an
// index would collide with the hardened range (EVM) or overflow the hardening
// offset (Solana), silently producing a wallet outside BIP-44 / SLIP-10.
const MaxIndex uint32 = hdkeychain.HardenedKeyStart - 1

// ErrIndexOutOfRange is returned for an account index above MaxIndex.
var ErrIndexOutOfRange = fmt.Errorf("wallet: account index must be at most %d", MaxIndex)

// Derive returns the deposit wallet for an account index on a network. The same
// mnemonic, network and index always give the same wallet.
func (hd *HD) Derive(index uint32, networkType domain.NetworkType) (*domain.DerivedWallet, error) {
	if index > MaxIndex {
		return nil, fmt.Errorf("%w (got %d)", ErrIndexOutOfRange, index)
	}
	switch networkType {
	case domain.EVM:
		return hd.deriveEVM(index, networkType)
	case domain.SVM:
		return hd.deriveSVM(index, networkType)
	default:
		return nil, fmt.Errorf("wallet: unsupported network type: %s", networkType)
	}
}

func NewHD(mnemonic string) (*HD, error) {
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, fmt.Errorf("wallet: invalid mnemonic")
	}

	// no passphrase — passphrase would change all derived addresses
	seed := bip39.NewSeed(mnemonic, "")

	master, err := hdkeychain.NewMaster(seed, &chaincfg.MainNetParams)
	if err != nil {
		return nil, fmt.Errorf("wallet: failed to create master key: %w", err)
	}

	return &HD{master: master, seed: seed}, nil
}
