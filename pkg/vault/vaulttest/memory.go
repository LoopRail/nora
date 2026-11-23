// Package vaulttest provides test doubles for [vault.Reader].
//
// It exists for tests only. Production code must use [vault.New], which talks
// to a real Vault; nothing in a running service should import this package.
package vaulttest

import (
	"context"
	"fmt"

	"github.com/LoopRail/nora/pkg/vault"
)

// Memory is a [vault.Reader] backed by a plain map, so a test can supply fake
// secrets without running a Vault server.
//
//	r := vaulttest.NewMemory(map[string]map[string]any{
//		"app/db": {"password": "hunter2"},
//	})
type Memory struct {
	secrets map[string]map[string]any
}

var _ vault.Reader = (*Memory)(nil)

// NewMemory returns a Reader serving the given secrets, keyed by path.
func NewMemory(secrets map[string]map[string]any) *Memory {
	return &Memory{secrets: secrets}
}

// GetSecret returns a copy of the secret at path, so callers cannot mutate the store.
func (m *Memory) GetSecret(_ context.Context, path string) (map[string]any, error) {
	data, ok := m.secrets[path]
	if !ok {
		return nil, fmt.Errorf("%w: %s", vault.ErrNotFound, path)
	}
	out := make(map[string]any, len(data))
	for k, v := range data {
		out[k] = v
	}
	return out, nil
}

// GetSecretValue returns one field of the secret at path as a string.
func (m *Memory) GetSecretValue(ctx context.Context, path, key string) (string, error) {
	data, err := m.GetSecret(ctx, path)
	if err != nil {
		return "", err
	}
	return vault.Value(data, path, key)
}
