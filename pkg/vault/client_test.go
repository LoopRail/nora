package vault

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func vaultServer(t *testing.T, secrets map[string]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/v1/kv/data/")
		data, ok := secrets[path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNewClient_RequiresAddress(t *testing.T) {
	if _, err := NewClient(Config{}); err == nil {
		t.Fatal("expected error for empty address")
	}
}

func TestGetSecretValue(t *testing.T) {
	srv := vaultServer(t, map[string]map[string]any{"rpc": {"url": "https://rpc.example", "port": 8545}})
	c, err := NewClient(Config{Address: srv.URL, Token: "tok", MountPath: "kv"})
	if err != nil {
		t.Fatal(err)
	}

	if v, err := c.GetSecretValue("rpc", "url"); err != nil || v != "https://rpc.example" {
		t.Errorf("url = %q, %v", v, err)
	}
	if v, err := c.GetSecretValue("rpc", "port"); err != nil || v != "8545" {
		t.Errorf("non-string values are formatted: %q, %v", v, err)
	}
	if _, err := c.GetSecretValue("rpc", "missing"); err == nil {
		t.Error("expected error for missing key")
	}
	if _, err := c.GetSecretValue("nope", "url"); err == nil {
		t.Error("expected error for missing secret")
	}
}

func TestGetSecret_BadTokenFails(t *testing.T) {
	srv := vaultServer(t, map[string]map[string]any{"rpc": {"url": "x"}})
	c, _ := NewClient(Config{Address: srv.URL, Token: "wrong", MountPath: "kv"})
	if _, err := c.GetSecret("rpc"); err == nil {
		t.Error("expected permission error")
	}
}

func TestNewClient_DefaultMount(t *testing.T) {
	c, err := NewClient(Config{Address: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if c.mount != "secret" {
		t.Errorf("mount = %q, want secret", c.mount)
	}
}
