package config

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/vault"
)

func TestRPCValidate(t *testing.T) {
	tests := []struct {
		name    string
		rpc     RPC
		wantErr bool
	}{
		{"http only", RPC{HTTP: "https://x.example"}, false},
		{"http+wss", RPC{HTTP: "http://x", WSS: "wss://x"}, false},
		{"plain ws allowed", RPC{HTTP: "http://x", WSS: "ws://x"}, false},
		{"missing http", RPC{WSS: "wss://x"}, true},
		{"http without scheme", RPC{HTTP: "x.example"}, true},
		{"ws scheme on http", RPC{HTTP: "wss://x"}, true},
		{"wss without scheme", RPC{HTTP: "http://x", WSS: "x.example"}, true},
	}
	for _, tt := range tests {
		if err := tt.rpc.Validate(); (err != nil) != tt.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
}

func TestTokensConfig_Lookups(t *testing.T) {
	cfg := TokensConfig{Chains: map[string]ChainConfig{
		"base": {ChainID: 8453, Tokens: []domain.Token{{Symbol: "USDC", Address: "0xabc"}}},
	}}

	chain, name, ok := cfg.ChainByID(8453)
	if !ok || name != "base" || chain.ChainID != 8453 {
		t.Errorf("ChainByID = %+v, %q, %v", chain, name, ok)
	}
	if _, _, ok := cfg.ChainByID(1); ok {
		t.Error("unexpected chain 1")
	}

	c := cfg.Chains["base"]
	if tok, ok := c.TokenBySymbol("USDC"); !ok || tok.Address != "0xabc" {
		t.Errorf("TokenBySymbol = %+v, %v", tok, ok)
	}
	if _, ok := c.TokenBySymbol("DAI"); ok {
		t.Error("unexpected DAI")
	}
}

func TestRedisAddrs(t *testing.T) {
	rc := RedisConfig{Host: "redis", Port: 6379}
	if got := rc.GetRedisAddr(); got != "redis:6379" {
		t.Errorf("GetRedisAddr = %q", got)
	}
	if got := rc.GetRedisExternalAddr(); got != "redis:6379" {
		t.Errorf("external falls back to internal, got %q", got)
	}
	rc.Addr, rc.ExternalAddr = "r:1", "pub:2"
	if rc.GetRedisAddr() != "r:1" || rc.GetRedisExternalAddr() != "pub:2" {
		t.Errorf("explicit addrs ignored: %q %q", rc.GetRedisAddr(), rc.GetRedisExternalAddr())
	}
}

func TestDatabaseURLAndAddr(t *testing.T) {
	db := DatabaseConfig{DB: "postgres", User: "u", Password: "p", Host: "h", Port: 5432, Name: "n"}
	if got := db.GetDatabaseURL(); got != "postgres://u:p@h:5432/n?sslmode=disable" {
		t.Errorf("URL = %q", got)
	}
	if got := db.GetDatabaseExternalAddr(); got != "h:5432" {
		t.Errorf("addr = %q", got)
	}
	db.DatabaseURL, db.ExternalAddr = "postgres://explicit", "ext:1"
	if db.GetDatabaseURL() != "postgres://explicit" || db.GetDatabaseExternalAddr() != "ext:1" {
		t.Error("explicit values ignored")
	}
}

func TestValidateRequiredFields(t *testing.T) {
	if err := validate([]string{"redis_host"}, &RedisConfig{Host: "h"}); err != nil {
		t.Errorf("unexpected: %v", err)
	}
	if err := validate([]string{"redis_host"}, &RedisConfig{}); err == nil || !strings.Contains(err.Error(), "redis_host is required") {
		t.Errorf("err = %v", err)
	}
	if err := validate([]string{"nope"}, &RedisConfig{}); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("err = %v", err)
	}
	if err := validate([]string{"x"}, 5); err == nil {
		t.Error("expected error for non-struct")
	}
}

func TestLoadConfig_Errors(t *testing.T) {
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing file err = %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("env: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(bad); err == nil {
		t.Error("expected error for invalid yaml")
	}
}

// Every shipped config must load; this catches drift between the YAML files
// and the structs they decode into.
func TestLoadConfig_ShippedConfigsLoad(t *testing.T) {
	configDir := filepath.Join("..", "..", "..", "config")
	// Satisfy `${VAR:?}` placeholders used for secrets.
	for _, f := range []string{"mainnet.yaml", "testnet.yaml"} {
		raw, err := os.ReadFile(filepath.Join(configDir, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\$\{([A-Z_]+):\?`).FindAllStringSubmatch(string(raw), -1) {
			t.Setenv(m[1], "test-key")
		}
	}

	for _, name := range []string{"config.dev.yaml", "config.staging.yaml", "config.prod.yaml"} {
		cfg, err := LoadConfig(filepath.Join(configDir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(cfg.Chain.Chains) == 0 {
			t.Errorf("%s: no chains loaded", name)
		}
		if cfg.Indexer.HealthAddr == "" {
			t.Errorf("%s: health_addr empty", name)
		}
		for cname, ch := range cfg.Chain.Chains {
			if err := ch.RPC.Validate(); err != nil {
				t.Errorf("%s/%s: %v", name, cname, err)
			}
			if len(ch.Tokens) == 0 {
				t.Errorf("%s/%s: no tokens", name, cname)
			}
		}
	}
}

func TestResolveVaultRefs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secrets := map[string]map[string]any{
			"/v1/secret/data/alchemy": {"key": "KEY123", "value": "VAL"},
		}
		data, ok := secrets[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	defer srv.Close()
	client, err := vault.NewClient(vault.Config{Address: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct{ in, want string }{
		{"https://rpc.example/v2/vault:alchemy/key", "https://rpc.example/v2/KEY123"},
		{"vault:alchemy", "VAL"}, // default key is "value"
		{"https://plain.example", "https://plain.example"},
	}
	for _, tt := range tests {
		got, err := resolveVaultRefs(client, tt.in)
		if err != nil || got != tt.want {
			t.Errorf("resolveVaultRefs(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}

	if _, err := resolveVaultRefs(client, "x/vault:missing/key"); err == nil {
		t.Error("expected error for unknown secret")
	}
}

func writeCfg(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
