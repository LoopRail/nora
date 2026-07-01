package wallet

import (
	"fmt"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/ethereum/go-ethereum/crypto"
)

func NewPoolWallet(privateKeyHex string) (*domain.PoolWallet, error) {
	privKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, fmt.Errorf("wallet: invalid pool wallet private key: %w", err)
	}

	return &domain.PoolWallet{
		Address:    crypto.PubkeyToAddress(privKey.PublicKey),
		PrivateKey: privKey,
	}, nil
}
