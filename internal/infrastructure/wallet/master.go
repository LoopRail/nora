package wallet

import (
	"context"
	"fmt"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/vault"
)

// DefaultPrivateKeyField is the secret field read when none is configured.
const DefaultPrivateKeyField = "private_key"

// MasterSecret says where the master wallet's secret lives. It carries
// locations only, never secret values.
type MasterSecret struct {
	// Path of the secret, relative to the secrets engine mount.
	Path string
	// PrivateKeyField holds the pool wallet's hex private key (default "private_key").
	PrivateKeyField string
	// MnemonicField optionally holds the HD mnemonic. Empty means do not load one.
	MnemonicField string
}

// Master is the key material loaded from the secret store. Hold it only in
// the process that signs, and call Destroy when finished.
type Master struct {
	// Pool is the omnibus wallet that pays gas and receives sweeps.
	Pool *domain.PoolWallet
	// HD derives deposit addresses; nil unless a mnemonic field was configured.
	HD *HD
}

// LoadMaster reads the master wallet secret through r in a single request and
// builds the wallets from it. Errors name the path and field involved but
// never include any secret value.
func LoadMaster(ctx context.Context, r vault.Reader, src MasterSecret) (*Master, error) {
	if src.Path == "" {
		return nil, fmt.Errorf("wallet: master wallet secret path is not configured")
	}
	keyField := src.PrivateKeyField
	if keyField == "" {
		keyField = DefaultPrivateKeyField
	}

	data, err := r.GetSecret(ctx, src.Path)
	if err != nil {
		return nil, fmt.Errorf("wallet: load master wallet from %q: %w", src.Path, err)
	}

	rawKey, err := stringField(data, src.Path, keyField)
	if err != nil {
		return nil, err
	}
	pool, err := NewPoolWallet(rawKey)
	if err != nil {
		// NewPoolWallet's error is already value-free; add where it came from.
		return nil, fmt.Errorf("%w (field %q in %q)", err, keyField, src.Path)
	}
	m := &Master{Pool: pool}

	if src.MnemonicField != "" {
		raw, err := stringField(data, src.Path, src.MnemonicField)
		if err != nil {
			return nil, err
		}
		hd, err := NewHD(strings.Join(strings.Fields(raw), " "))
		if err != nil {
			return nil, fmt.Errorf("%w (field %q in %q)", err, src.MnemonicField, src.Path)
		}
		m.HD = hd
	}
	return m, nil
}

func stringField(data map[string]any, path, field string) (string, error) {
	v, ok := data[field]
	if !ok {
		return "", fmt.Errorf("wallet: field %q not found in secret %q: %w", field, path, vault.ErrKeyNotFound)
	}
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("wallet: field %q in secret %q must be a non-empty string", field, path)
	}
	return s, nil
}

// Destroy wipes the key material it can reach. Go cannot guarantee that no
// copy remains, so this is best effort and meant for orderly shutdown.
func (m *Master) Destroy() {
	if m == nil {
		return
	}
	if m.Pool != nil && m.Pool.PrivateKey != nil {
		m.Pool.PrivateKey.D.SetInt64(0)
	}
	if m.HD != nil {
		for i := range m.HD.seed {
			m.HD.seed[i] = 0
		}
	}
}
