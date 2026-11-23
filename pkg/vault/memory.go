package vault

import (
	"context"
	"fmt"
)

// Memory is an in-memory [Reader] for tests and local tooling.
//
//	r := vault.NewMemory(map[string]map[string]any{
//		"app/db": {"password": "hunter2"},
//	})
type Memory struct {
	secrets map[string]map[string]any
}

var _ Reader = (*Memory)(nil)

// NewMemory returns a Reader backed by the given secrets (keyed by path).
func NewMemory(secrets map[string]map[string]any) *Memory {
	return &Memory{secrets: secrets}
}

func (m *Memory) GetSecret(_ context.Context, path string) (map[string]any, error) {
	data, ok := m.secrets[path]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	out := make(map[string]any, len(data))
	for k, v := range data {
		out[k] = v
	}
	return out, nil
}

func (m *Memory) GetSecretValue(ctx context.Context, path, key string) (string, error) {
	data, err := m.GetSecret(ctx, path)
	if err != nil {
		return "", err
	}
	return fieldValue(data, path, key)
}
