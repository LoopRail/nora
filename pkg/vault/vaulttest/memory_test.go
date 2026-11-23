package vaulttest

import (
	"context"
	"errors"
	"testing"

	"github.com/LoopRail/nora/pkg/vault"
)

func TestMemory(t *testing.T) {
	m := NewMemory(map[string]map[string]any{"a/b": {"k": "v", "n": 7}})
	if v, err := m.GetSecretValue(context.Background(), "a/b", "k"); err != nil || v != "v" {
		t.Errorf("value = %q, %v", v, err)
	}
	if v, _ := m.GetSecretValue(context.Background(), "a/b", "n"); v != "7" {
		t.Errorf("n = %q", v)
	}
	if _, err := m.GetSecret(context.Background(), "nope"); !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := m.GetSecretValue(context.Background(), "a/b", "nope"); !errors.Is(err, vault.ErrKeyNotFound) {
		t.Errorf("err = %v", err)
	}
	// Callers must not be able to mutate the store through the returned map.
	got, _ := m.GetSecret(context.Background(), "a/b")
	got["k"] = "tampered"
	if v, _ := m.GetSecretValue(context.Background(), "a/b", "k"); v != "v" {
		t.Error("Memory returned its internal map")
	}
}
