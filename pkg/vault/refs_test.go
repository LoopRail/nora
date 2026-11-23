package vault

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func sprint(a any) string  { return fmt.Sprint(a) }
func sprintv(a any) string { return fmt.Sprintf("%v %+v %#v", a, a, a) }

// mapReader is a minimal Reader for these tests. (The public test double lives
// in vaulttest, which imports this package, so it can't be used from here.)
type mapReader map[string]map[string]any

func (m mapReader) GetSecret(_ context.Context, path string) (map[string]any, error) {
	d, ok := m[path]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return d, nil
}

func (m mapReader) GetSecretValue(ctx context.Context, path, key string) (string, error) {
	d, err := m.GetSecret(ctx, path)
	if err != nil {
		return "", err
	}
	return Value(d, path, key)
}

func refReader() Reader {
	return mapReader(map[string]map[string]any{
		"alchemy":            {"key": "KEY123", "value": "VAL"},
		"nora/master-wallet": {"private_key": "abc"},
		"tricky":             {"value": "vault:alchemy/key"}, // a secret that looks like a reference
		"a":                  {"b/c": "slash-in-field"},
	})
}

func TestResolveRefs(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://rpc.example/v2/vault:alchemy/key", "https://rpc.example/v2/KEY123"},
		{"vault:alchemy", "VAL"}, // field defaults to "value"
		{"vault:alchemy/", "VAL"},
		{"vault:nora/master-wallet#private_key", "abc"}, // explicit form supports nested paths
		{"vault:/nora/master-wallet#private_key", "abc"},
		{"plain https://x.example", "plain https://x.example"},
		{"", ""},
		{"a=vault:alchemy/key b=vault:alchemy/value", "a=KEY123 b=VAL"}, // several refs
		{`"vault:alchemy/key"`, `"KEY123"`},                             // stops at quotes
		{"vault:a#b/c", "slash-in-field"},
	}
	for _, tt := range tests {
		got, err := ResolveRefs(context.Background(), refReader(), tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ResolveRefs(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}

func TestResolveRefs_ResolvedValuesAreNotScannedAgain(t *testing.T) {
	got, err := ResolveRefs(context.Background(), refReader(), "vault:tricky")
	if err != nil || got != "vault:alchemy/key" {
		t.Errorf("got %q, %v; the secret's own text must come back verbatim", got, err)
	}
}

func TestResolveRefs_Errors(t *testing.T) {
	r := refReader()
	if _, err := ResolveRefs(context.Background(), r, "x/vault:missing/key"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown secret err = %v", err)
	}
	if _, err := ResolveRefs(context.Background(), r, "vault:alchemy/nope"); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("unknown field err = %v", err)
	}
	if _, err := ResolveRefs(context.Background(), r, "vault:"); err == nil {
		t.Error("empty reference must be an error")
	}
	if _, err := ResolveRefs(context.Background(), r, "vault:#field"); err == nil {
		t.Error("reference without a path must be an error")
	}
}

func TestResolveRefs_ErrorsNeverContainSurroundingText(t *testing.T) {
	_, err := ResolveRefs(context.Background(), refReader(), "https://rpc.example/SECRETKEY/vault:")
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("err = %v; surrounding text may hold secrets and must not be echoed", err)
	}
}
