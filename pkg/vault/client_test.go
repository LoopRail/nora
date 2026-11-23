package vault

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeVault is a tiny Vault HTTP API: KV v1/v2 reads, AppRole login and a
// switchable token whitelist.
type fakeVault struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	validTokens map[string]bool
	secrets     map[string]map[string]any // "<mount>/<path>" -> fields
	kv          int
	logins      int
	issued      []string
	lastNS      string
	reads       int
	delay       time.Duration
}

func newFakeVault(t *testing.T, kv int, secrets map[string]map[string]any) *fakeVault {
	t.Helper()
	f := &fakeVault{t: t, kv: kv, secrets: secrets, validTokens: map[string]bool{"tok": true}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVault) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	delay := f.delay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastNS = r.Header.Get("X-Vault-Namespace")
	path := strings.TrimPrefix(r.URL.Path, "/v1/")

	if path == "auth/approle/login" || path == "auth/custom-approle/login" {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["role_id"] != "role" || body["secret_id"] != "secret" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":["invalid role or secret ID"]}`))
			return
		}
		f.logins++
		tok := "approle-token-" + string(rune('0'+f.logins))
		f.validTokens[tok] = true
		f.issued = append(f.issued, tok)
		writeJSON(w, map[string]any{"auth": map[string]any{"client_token": tok}})
		return
	}

	f.reads++
	if !f.validTokens[r.Header.Get("X-Vault-Token")] {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
		return
	}

	key := path
	if f.kv == 2 {
		key = strings.Replace(path, "/data/", "/", 1)
	}
	data, ok := f.secrets[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.kv == 2 {
		if data == nil { // deleted version
			writeJSON(w, map[string]any{"data": map[string]any{"data": nil}})
			return
		}
		writeJSON(w, map[string]any{"data": map[string]any{"data": data, "metadata": map[string]any{"version": 1}}})
		return
	}
	writeJSON(w, map[string]any{"data": data})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestNew_RequiresAddress(t *testing.T) {
	if _, err := New(context.Background(), Config{}); err == nil {
		t.Fatal("expected error for empty address")
	}
}

func TestKV2_ReadsSecretsAndValues(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"kv/app/rpc": {"url": "https://rpc.example", "port": 8545, "tls": true}})
	c, err := New(ctx(t), Config{Address: f.srv.URL, Token: "tok", MountPath: "kv"})
	if err != nil {
		t.Fatal(err)
	}

	if v, err := c.GetSecretValue(ctx(t), "app/rpc", "url"); err != nil || v != "https://rpc.example" {
		t.Errorf("url = %q, %v", v, err)
	}
	if v, _ := c.GetSecretValue(ctx(t), "app/rpc", "port"); v != "8545" {
		t.Errorf("numbers are formatted, got %q", v)
	}
	if v, _ := c.GetSecretValue(ctx(t), "/app/rpc/", "tls"); v != "true" {
		t.Errorf("leading/trailing slashes must be ignored, got %q", v)
	}
	all, err := c.GetSecret(ctx(t), "app/rpc")
	if err != nil || len(all) != 3 {
		t.Errorf("GetSecret = %v, %v", all, err)
	}
}

func TestKV1_ReadsSecrets(t *testing.T) {
	f := newFakeVault(t, 1, map[string]map[string]any{"legacy/app": {"password": "hunter2"}})
	c, err := New(ctx(t), Config{Address: f.srv.URL, Token: "tok", MountPath: "legacy", KVVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.GetSecretValue(ctx(t), "app", "password"); err != nil || v != "hunter2" {
		t.Errorf("value = %q, %v", v, err)
	}
}

func TestDefaultMountIsSecret(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "tok"})
	if v, err := c.GetSecretValue(ctx(t), "x", "k"); err != nil || v != "v" {
		t.Errorf("value = %q, %v", v, err)
	}
}

func TestNamespaceHeaderIsSent(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "tok", Namespace: "team-a"})
	if _, err := c.GetSecret(ctx(t), "x"); err != nil {
		t.Fatal(err)
	}
	if f.lastNS != "team-a" {
		t.Errorf("namespace header = %q", f.lastNS)
	}
}

func TestErrors_AreTypedAndNeverLeakValues(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{
		"secret/app":     {"api_key": "SUPER-SECRET-VALUE", "nested": map[string]any{"a": 1}, "gone": nil},
		"secret/deleted": nil,
	})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "tok"})

	if _, err := c.GetSecret(ctx(t), "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing secret err = %v, want ErrNotFound", err)
	}
	if _, err := c.GetSecret(ctx(t), "deleted"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted version err = %v, want ErrNotFound", err)
	}
	_, err := c.GetSecretValue(ctx(t), "app", "nope")
	if !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("missing key err = %v, want ErrKeyNotFound", err)
	}
	if _, err := c.GetSecretValue(ctx(t), "app", "gone"); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("null field err = %v, want ErrKeyNotFound", err)
	}
	_, err = c.GetSecretValue(ctx(t), "app", "nested")
	if err == nil || strings.Contains(err.Error(), "SUPER-SECRET-VALUE") {
		t.Errorf("non-scalar err = %v", err)
	}

	// No error from any path may contain the secret value.
	for _, key := range []string{"nope", "nested", "gone"} {
		if _, err := c.GetSecretValue(ctx(t), "app", key); err != nil && strings.Contains(err.Error(), "SUPER-SECRET-VALUE") {
			t.Errorf("error leaks the secret: %v", err)
		}
	}
}

func TestBadTokenFails(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "wrong"})
	if _, err := c.GetSecret(ctx(t), "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want a permission error (not ErrNotFound)", err)
	}
}

func TestAppRole_LogsInAtStartupAndUsesTheToken(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, err := New(ctx(t), Config{Address: f.srv.URL, AppRole: AppRoleConfig{RoleID: "role", SecretID: "secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.logins != 1 {
		t.Fatalf("logins = %d, want 1 at startup", f.logins)
	}
	if v, err := c.GetSecretValue(ctx(t), "x", "k"); err != nil || v != "v" {
		t.Errorf("value = %q, %v", v, err)
	}
}

func TestAppRole_BadCredentialsFailAtStartup(t *testing.T) {
	f := newFakeVault(t, 2, nil)
	_, err := New(ctx(t), Config{Address: f.srv.URL, AppRole: AppRoleConfig{RoleID: "role", SecretID: "WRONG"}})
	if err == nil || !strings.Contains(err.Error(), "approle login") {
		t.Errorf("err = %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "WRONG") {
		t.Error("error leaks the secret id")
	}
}

func TestAppRole_CustomMountPath(t *testing.T) {
	f := newFakeVault(t, 2, nil)
	if _, err := New(ctx(t), Config{Address: f.srv.URL, AppRole: AppRoleConfig{RoleID: "role", SecretID: "secret", MountPath: "/custom-approle/"}}); err != nil {
		t.Fatal(err)
	}
}

func TestAppRole_ReLoginWhenTheTokenExpires(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, err := New(ctx(t), Config{Address: f.srv.URL, AppRole: AppRoleConfig{RoleID: "role", SecretID: "secret"}})
	if err != nil {
		t.Fatal(err)
	}

	f.mu.Lock() // the first token expires
	f.validTokens[f.issued[0]] = false
	f.mu.Unlock()

	if v, err := c.GetSecretValue(ctx(t), "x", "k"); err != nil || v != "v" {
		t.Fatalf("read after expiry = %q, %v", v, err)
	}
	if f.logins != 2 {
		t.Errorf("logins = %d, want a second login", f.logins)
	}
}

func TestTokenAuth_DoesNotTryToReLogin(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "tok"})
	f.mu.Lock()
	f.validTokens["tok"] = false
	f.mu.Unlock()
	if _, err := c.GetSecret(ctx(t), "x"); err == nil {
		t.Error("expected a permission error")
	}
	if f.logins != 0 {
		t.Errorf("token auth must not attempt a login, got %d", f.logins)
	}
}

func TestTokenFallsBackToEnvironment(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	t.Setenv("VAULT_TOKEN", "tok")
	c, err := New(ctx(t), Config{Address: f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.GetSecretValue(ctx(t), "x", "k"); err != nil || v != "v" {
		t.Errorf("value = %q, %v", v, err)
	}
}

func TestRequestTimeoutAndContextCancellation(t *testing.T) {
	f := newFakeVault(t, 2, map[string]map[string]any{"secret/x": {"k": "v"}})
	c, _ := New(ctx(t), Config{Address: f.srv.URL, Token: "tok", TimeoutSeconds: 1})
	f.mu.Lock()
	f.delay = 1500 * time.Millisecond
	f.mu.Unlock()

	start := time.Now()
	if _, err := c.GetSecret(context.Background(), "x"); err == nil {
		t.Error("expected a timeout")
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("timeout not enforced: took %v", time.Since(start))
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.GetSecret(cctx, "x"); err == nil {
		t.Error("cancelled context must fail the read")
	}
}

func TestCustomCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"data": map[string]any{"data": map[string]any{"k": "v"}}})
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := New(ctx(t), Config{Address: srv.URL, Token: "tok", CACert: ca})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.GetSecretValue(ctx(t), "x", "k"); err != nil || v != "v" {
		t.Errorf("TLS read = %q, %v", v, err)
	}

	// Without the CA the self-signed certificate must be rejected.
	plain, _ := New(ctx(t), Config{Address: srv.URL, Token: "tok"})
	if _, err := plain.GetSecret(ctx(t), "x"); err == nil {
		t.Error("untrusted certificate was accepted")
	}

	if _, err := New(ctx(t), Config{Address: srv.URL, Token: "tok", CACert: "/does/not/exist.pem"}); err == nil {
		t.Error("missing CA file must be an error")
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"ok token", Config{Address: "http://v:8200", Token: "t"}, ""},
		{"ok approle", Config{Address: "https://v", AppRole: AppRoleConfig{RoleID: "r", SecretID: "s"}}, ""},
		{"ok no auth (env)", Config{Address: "http://v"}, ""},
		{"no address", Config{}, "address is required"},
		{"bare host", Config{Address: "v:8200"}, "full URL"},
		{"bad kv", Config{Address: "http://v", KVVersion: 3}, "kv_version"},
		{"negative timeout", Config{Address: "http://v", TimeoutSeconds: -1}, "timeout"},
		{"half approle", Config{Address: "http://v", AppRole: AppRoleConfig{RoleID: "r"}}, "both role_id and secret_id"},
		{"token and approle", Config{Address: "http://v", Token: "t", AppRole: AppRoleConfig{RoleID: "r", SecretID: "s"}}, "not both"},
	}
	for _, tt := range tests {
		err := tt.cfg.Validate()
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tt.name, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestConfigStringRedactsCredentials(t *testing.T) {
	cfg := Config{Address: "http://v:8200", Token: "s.SUPERSECRETTOKEN", AppRole: AppRoleConfig{SecretID: "SECRET-ID"}}
	for _, out := range []string{cfg.String(), cfg.GoString()} {
		if strings.Contains(out, "SUPERSECRETTOKEN") || strings.Contains(out, "SECRET-ID") {
			t.Errorf("credentials leaked: %s", out)
		}
	}
	if !strings.Contains(cfg.String(), "http://v:8200") {
		t.Errorf("address missing: %s", cfg.String())
	}
	// fmt verbs must go through the redacting methods too.
	if got := strings.Join([]string{sprint(cfg), sprintv(cfg)}, " "); strings.Contains(got, "SUPERSECRETTOKEN") {
		t.Errorf("fmt leaked the token: %s", got)
	}
}

func TestMemory(t *testing.T) {
	m := NewMemory(map[string]map[string]any{"a/b": {"k": "v", "n": 7}})
	if v, err := m.GetSecretValue(context.Background(), "a/b", "k"); err != nil || v != "v" {
		t.Errorf("value = %q, %v", v, err)
	}
	if v, _ := m.GetSecretValue(context.Background(), "a/b", "n"); v != "7" {
		t.Errorf("n = %q", v)
	}
	if _, err := m.GetSecret(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := m.GetSecretValue(context.Background(), "a/b", "nope"); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("err = %v", err)
	}
	// Callers must not be able to mutate the store through the returned map.
	got, _ := m.GetSecret(context.Background(), "a/b")
	got["k"] = "tampered"
	if v, _ := m.GetSecretValue(context.Background(), "a/b", "k"); v != "v" {
		t.Error("Memory returned its internal map")
	}
}
