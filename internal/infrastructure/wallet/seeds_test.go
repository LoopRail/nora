package wallet

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/vault"
	"github.com/LoopRail/nora/pkg/vault/vaulttest"
)

const seedMnemonic = "test test test test test test test test test test test junk"

// seedReadCounter counts how often the vault is asked.
type seedReadCounter struct {
	vault.Reader
	calls atomic.Int32
}

func (c *seedReadCounter) GetSecret(ctx context.Context, p string) (map[string]any, error) {
	c.calls.Add(1)
	return c.Reader.GetSecret(ctx, p)
}

func TestVaultSeeds_DerivesTheSameAddressesAsHD(t *testing.T) {
	r := vaulttest.NewMemory(map[string]map[string]any{"nora/acme": {"mnemonic": seedMnemonic}})
	seeds := NewVaultSeeds(r, "")
	hd, _ := NewHD(seedMnemonic)

	for _, network := range []domain.NetworkType{domain.EVM, domain.SVM} {
		derive, err := seeds.Deriver(context.Background(), "nora/acme", network)
		if err != nil {
			t.Fatal(err)
		}
		for _, idx := range []uint32{0, 1, 7, MaxIndex} {
			got, err := derive(idx)
			want, _ := hd.Derive(idx, network)
			if err != nil || got != string(want.Address) {
				t.Errorf("%s index %d: got %q, %v; want %q", network, idx, got, err, want.Address)
			}
		}
		if _, err := derive(MaxIndex + 1); err == nil {
			t.Errorf("%s: an index past the BIP-44 limit must fail", network)
		}
	}
}

func TestVaultSeeds_ReadsEachSecretOnce(t *testing.T) {
	r := &seedReadCounter{Reader: vaulttest.NewMemory(map[string]map[string]any{
		"a": {"mnemonic": seedMnemonic}, "b": {"mnemonic": seedMnemonic},
	})}
	seeds := NewVaultSeeds(r, "mnemonic")
	for i := 0; i < 5; i++ {
		seeds.Deriver(context.Background(), "a", domain.EVM)
		seeds.Deriver(context.Background(), "a", domain.SVM)
	}
	seeds.Deriver(context.Background(), "b", domain.EVM)
	if r.calls.Load() != 2 {
		t.Errorf("%d vault reads, want 2 (one per secret)", r.calls.Load())
	}
}

func TestVaultSeeds_CustomFieldAndWhitespace(t *testing.T) {
	r := vaulttest.NewMemory(map[string]map[string]any{"p": {"seed_phrase": "  test test test test\ttest test test test test test test   junk\n"}})
	derive, err := NewVaultSeeds(r, "seed_phrase").Deriver(context.Background(), "p", domain.EVM)
	if err != nil {
		t.Fatal(err)
	}
	hd, _ := NewHD(seedMnemonic)
	want, _ := hd.Derive(0, domain.EVM)
	if got, _ := derive(0); got != string(want.Address) {
		t.Errorf("got %q, want %q", got, want.Address)
	}
}

func TestVaultSeeds_Failures_NeverLeakTheSecret(t *testing.T) {
	const secretValue = "super secret words that are not a mnemonic"
	r := vaulttest.NewMemory(map[string]map[string]any{
		"bad":     {"mnemonic": secretValue},
		"nofield": {"other": "x"},
		"notstr":  {"mnemonic": 12345},
		"empty":   {"mnemonic": "  "},
	})
	seeds := NewVaultSeeds(r, "")
	ctx := context.Background()

	_, err := seeds.Deriver(ctx, "missing", domain.EVM)
	if !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("a missing secret must wrap vault.ErrNotFound: %v", err)
	}
	_, err = seeds.Deriver(ctx, "nofield", domain.EVM)
	if !errors.Is(err, vault.ErrKeyNotFound) {
		t.Errorf("a missing field must wrap vault.ErrKeyNotFound: %v", err)
	}
	for _, p := range []string{"bad", "notstr", "empty"} {
		_, err := seeds.Deriver(ctx, p, domain.EVM)
		if err == nil {
			t.Errorf("%s: expected an error", p)
		} else if strings.Contains(err.Error(), secretValue) || strings.Contains(err.Error(), "12345") {
			t.Errorf("%s: the secret leaked into the error: %v", p, err)
		}
	}
	for _, n := range []domain.NetworkType{domain.Stellar, "bitcoin"} {
		if _, err := seeds.Deriver(ctx, "bad", n); err == nil {
			t.Errorf("%s has no derivation and must be refused", n)
		}
	}
}

func TestVaultSeeds_Destroy(t *testing.T) {
	r := &seedReadCounter{Reader: vaulttest.NewMemory(map[string]map[string]any{"a": {"mnemonic": seedMnemonic}})}
	seeds := NewVaultSeeds(r, "")
	seeds.Deriver(context.Background(), "a", domain.EVM)
	seeds.Destroy()
	seeds.Deriver(context.Background(), "a", domain.EVM) // must reload, not reuse a wiped seed
	if r.calls.Load() != 2 {
		t.Errorf("after Destroy the seed must be re-read: %d reads", r.calls.Load())
	}
	derive, _ := seeds.Deriver(context.Background(), "a", domain.EVM)
	hd, _ := NewHD(seedMnemonic)
	want, _ := hd.Derive(3, domain.EVM)
	if got, _ := derive(3); got != string(want.Address) {
		t.Error("a reloaded seed must derive correctly")
	}
}
