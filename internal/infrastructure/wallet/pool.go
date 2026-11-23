package wallet

import (
	"fmt"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/ethereum/go-ethereum/crypto"
)

// NewPoolWallet builds the pool wallet from a hex private key. A leading 0x and
// surrounding whitespace are accepted since secret stores often hold either.
// Errors never include the key.
func NewPoolWallet(privateKeyHex string) (*domain.PoolWallet, error) {
	hexKey := strings.TrimSpace(privateKeyHex)
	hexKey = strings.TrimPrefix(strings.TrimPrefix(hexKey, "0x"), "0X")

	privKey, err := crypto.HexToECDSA(hexKey)
	if err != nil {
		// err can quote the input, so report only the expected shape.
		return nil, fmt.Errorf("wallet: invalid pool wallet private key: expected 64 hex characters")
	}

	return &domain.PoolWallet{
		Address:    crypto.PubkeyToAddress(privKey.PublicKey),
		PrivateKey: privKey,
	}, nil
}
