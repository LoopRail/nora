package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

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
		for cname, ch := range cfg.Chains() {
			if err := ch.RPC.Validate(); err != nil {
				t.Errorf("%s/%s: %v", name, cname, err)
			}
			if len(ch.Tokens) == 0 {
				t.Errorf("%s/%s: no tokens", name, cname)
			}
		}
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

func TestShippedConfigs_ExposeVaultAndMasterWalletSettings(t *testing.T) {
	configDir := filepath.Join("..", "..", "..", "config")
	for _, f := range []string{"mainnet.yaml", "testnet.yaml"} {
		raw, _ := os.ReadFile(filepath.Join(configDir, f))
		for _, m := range regexp.MustCompile(`\$\{([A-Z_]+):\?`).FindAllStringSubmatch(string(raw), -1) {
			t.Setenv(m[1], "test-key")
		}
	}
	t.Setenv("VAULT_ADDRESS", "https://vault.example:8200")
	t.Setenv("VAULT_NAMESPACE", "team-a")
	t.Setenv("VAULT_KV_VERSION", "1")
	t.Setenv("VAULT_ROLE_ID", "role")
	t.Setenv("VAULT_SECRET_ID", "secret")
	t.Setenv("MASTER_WALLET_SECRET_PATH", "ops/hot-wallet")
	t.Setenv("MASTER_WALLET_PRIVATE_KEY_FIELD", "pk")
	t.Setenv("MASTER_WALLET_MNEMONIC_FIELD", "seed")

	for _, name := range []string{"config.dev.yaml", "config.staging.yaml", "config.prod.yaml"} {
		cfg, err := LoadConfig(filepath.Join(configDir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		v := cfg.Storage.Vault
		if v.Address != "https://vault.example:8200" || v.Namespace != "team-a" || v.KVVersion != 1 ||
			v.AppRole.RoleID != "role" || v.AppRole.SecretID != "secret" || v.TimeoutSeconds != 10 || v.MountPath != "secret" {
			t.Errorf("%s: vault config not read from the environment: %+v", name, v)
		}
		m := cfg.Wallet.Master
		if m.SecretPath != "ops/hot-wallet" || m.PrivateKeyField != "pk" || m.MnemonicField != "seed" {
			t.Errorf("%s: master wallet = %+v", name, m)
		}
	}
}

func TestShippedConfigs_DefaultsKeepVaultOffAndMasterPathSet(t *testing.T) {
	configDir := filepath.Join("..", "..", "..", "config")
	for _, f := range []string{"mainnet.yaml", "testnet.yaml"} {
		raw, _ := os.ReadFile(filepath.Join(configDir, f))
		for _, m := range regexp.MustCompile(`\$\{([A-Z_]+):\?`).FindAllStringSubmatch(string(raw), -1) {
			t.Setenv(m[1], "test-key")
		}
	}
	cfg, err := LoadConfig(filepath.Join(configDir, "config.dev.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.Vault.Enabled {
		t.Error("vault must be off by default")
	}
	if cfg.Wallet.Master.SecretPath != "nora/master-wallet" || cfg.Wallet.Master.MnemonicField != "" {
		t.Errorf("master defaults = %+v", cfg.Wallet.Master)
	}
}

func sprint(a any) string  { return fmt.Sprint(a) }
func sprintv(a any) string { return fmt.Sprintf("%v %+v %#v", a, a, a) }

func TestShippedConfigs_ExposeLedgerSettings(t *testing.T) {
	configDir := filepath.Join("..", "..", "..", "config")
	for _, f := range []string{"mainnet.yaml", "testnet.yaml"} {
		raw, _ := os.ReadFile(filepath.Join(configDir, f))
		for _, m := range regexp.MustCompile(`\$\{([A-Z_]+):\?`).FindAllStringSubmatch(string(raw), -1) {
			t.Setenv(m[1], "test-key")
		}
	}
	t.Setenv("LEDGER_ENABLED", "true")
	t.Setenv("LEDGER_HOST", "https://blnk.example:5001")
	t.Setenv("LEDGER_API_KEY", "ledger-secret")
	t.Setenv("LEDGER_TIMEOUT_SECONDS", "7")
	t.Setenv("LEDGER_CUSTOMER_LEDGER_ID", "ldg_customers")

	for _, name := range []string{"config.dev.yaml", "config.staging.yaml", "config.prod.yaml"} {
		cfg, err := LoadConfig(filepath.Join(configDir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		l := cfg.Ledger
		if !l.Enabled || l.Host != "https://blnk.example:5001" || l.APIKey != "ledger-secret" || l.TimeoutSeconds != 7 || l.CustomerLedgerID != "ldg_customers" {
			t.Errorf("%s: ledger = %+v", name, l)
		}
	}

	// Defaults: off, so nothing changes for deployments that don't use the ledger.
	for _, k := range []string{"LEDGER_ENABLED", "LEDGER_HOST", "LEDGER_API_KEY", "LEDGER_TIMEOUT_SECONDS", "LEDGER_CUSTOMER_LEDGER_ID"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	cfg, err := LoadConfig(filepath.Join(configDir, "config.dev.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ledger.Enabled || cfg.Ledger.Host != "http://localhost:5001" || cfg.Ledger.TimeoutSeconds != 30 {
		t.Errorf("defaults = %+v", cfg.Ledger)
	}
}

func TestGetDatabaseURL(t *testing.T) {
	base := DatabaseConfig{Host: "db.internal", Port: 5432, Name: "nora", User: "nora", Password: "secret"}

	if got := base.GetDatabaseURL(); got != "postgres://nora:secret@db.internal:5432/nora?sslmode=disable" {
		t.Errorf("default URL = %q (an unset database_db used to produce '://...')", got)
	}
	ssl := base
	ssl.SSLMode = "verify-full"
	if got := ssl.GetDatabaseURL(); !strings.HasSuffix(got, "sslmode=verify-full") {
		t.Errorf("sslmode ignored: %q", got)
	}

	// Credentials full of URL-hostile characters must survive a round trip.
	hostile := base
	hostile.User, hostile.Password = "us@er:x", `p@ss:w/rd?#%&=+ `
	u, err := url.Parse(hostile.GetDatabaseURL())
	if err != nil {
		t.Fatalf("unparsable URL %q: %v", hostile.GetDatabaseURL(), err)
	}
	pw, _ := u.User.Password()
	if u.User.Username() != hostile.User || pw != hostile.Password || u.Host != "db.internal:5432" || u.Path != "/nora" {
		t.Errorf("round trip lost data: user=%q pass=%q host=%q path=%q", u.User.Username(), pw, u.Host, u.Path)
	}

	v6 := base
	v6.Host = "::1"
	if got := v6.GetDatabaseURL(); !strings.Contains(got, "@[::1]:5432/") {
		t.Errorf("an IPv6 host must be bracketed: %q", got)
	}

	explicit := base
	explicit.DatabaseURL = "postgres://x:y@elsewhere/other"
	if explicit.GetDatabaseURL() != "postgres://x:y@elsewhere/other" {
		t.Error("an explicit database_url must win")
	}
}

func TestRedactedDatabaseURL(t *testing.T) {
	db := DatabaseConfig{Host: "h", Port: 1, Name: "n", User: "u", Password: "SUPERSECRET"}
	if got := db.RedactedDatabaseURL(); strings.Contains(got, "SUPERSECRET") || !strings.Contains(got, "h:1") {
		t.Errorf("redacted = %q", got)
	}
	db.DatabaseURL = "postgres://u:SUPERSECRET@h/n"
	if got := db.RedactedDatabaseURL(); strings.Contains(got, "SUPERSECRET") {
		t.Errorf("redacted explicit URL = %q", got)
	}
}

func TestStoreTransfers_OnInStagingAndProdOffInDevAndWhenOmitted(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	configDir := filepath.Join(filepath.Dir(file), "..", "..", "..", "config")
	for name, want := range map[string]bool{"config.dev.yaml": false, "config.staging.yaml": true, "config.prod.yaml": true} {
		cfg, err := LoadConfig(filepath.Join(configDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Indexer.StoreTransfers != want {
			t.Errorf("%s: store_transfers = %v, want %v (production must not skip storing deposits by default)", name, cfg.Indexer.StoreTransfers, want)
		}
	}
	var ic IndexerConfig
	if ic.StoreTransfers {
		t.Error("omitted must mean off, so existing configs behave as before")
	}
}
