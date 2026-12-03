package wallet

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/vault"
)

// DefaultMnemonicField is the secret field read when none is configured.
const DefaultMnemonicField = "mnemonic"

// VaultSeeds is the ports.SeedProvider backed by a secret store. Each master wallet's
// HD mnemonic is a field of a secret at its SecretRef path. A seed is read once and kept
// in memory for the life of the process, so creating wallets does not hit the vault
// every time. It never writes a seed to disk or to an error message.
type VaultSeeds struct {
	reader vault.Reader
	field  string

	mu    sync.Mutex
	cache map[string]*HD
}

var _ ports.SeedProvider = (*VaultSeeds)(nil)

// NewVaultSeeds reads mnemonics from field (default "mnemonic") of each secret.
func NewVaultSeeds(r vault.Reader, mnemonicField string) *VaultSeeds {
	if mnemonicField == "" {
		mnemonicField = DefaultMnemonicField
	}
	return &VaultSeeds{reader: r, field: mnemonicField, cache: map[string]*HD{}}
}

func (v *VaultSeeds) Deriver(ctx context.Context, secretRef string, network domain.NetworkType) (ports.AddressDeriver, error) {
	if network != domain.EVM && network != domain.SVM {
		return nil, fmt.Errorf("wallet: no address derivation for network %q", network)
	}
	hd, err := v.load(ctx, secretRef)
	if err != nil {
		return nil, err
	}
	return func(index uint32) (string, error) {
		d, err := hd.Derive(index, network)
		if err != nil {
			return "", err
		}
		return string(d.Address), nil
	}, nil
}

func (v *VaultSeeds) load(ctx context.Context, secretRef string) (*HD, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if hd, ok := v.cache[secretRef]; ok {
		return hd, nil
	}
	data, err := v.reader.GetSecret(ctx, secretRef)
	if err != nil {
		return nil, fmt.Errorf("wallet: load master secret %q: %w", secretRef, err)
	}
	raw, err := stringField(data, secretRef, v.field)
	if err != nil {
		return nil, err
	}
	hd, err := NewHD(strings.Join(strings.Fields(raw), " "))
	if err != nil {
		// NewHD's error is value-free; say where the bad mnemonic came from.
		return nil, fmt.Errorf("%w (field %q in %q)", err, v.field, secretRef)
	}
	v.cache[secretRef] = hd
	return hd, nil
}

// Destroy forgets every loaded seed. Best effort, for orderly shutdown.
func (v *VaultSeeds) Destroy() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for ref, hd := range v.cache {
		for i := range hd.seed {
			hd.seed[i] = 0
		}
		delete(v.cache, ref)
	}
}
