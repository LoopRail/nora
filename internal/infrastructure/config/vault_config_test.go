package config

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func vaultServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		secrets := map[string]map[string]any{
			"/v1/secret/data/rpc/base": {"url": "https://base.example/v2/BASE-KEY", "wss": "wss://base.example/ws/BASE-KEY"},
			"/v1/secret/data/helius":   {"value": "https://sol.example/?api-key=SOL-KEY"},
		}
		data, ok := secrets[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func cfgWithVault(addr, token string) string {
	return `
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  base:
    chain_id: 8453
    network_type: evm
    rpc:
      http: "vault:rpc/base#url"
      wss: "vault:rpc/base#wss"
    confirmations: 5
    tokens: [{symbol: USDC, address: "` + evmUSDC + `", decimals: 6}]
  solana:
    chain_id: 800000001
    network_type: svm
    rpc: {http: "vault:helius"}
    confirmations: 32
    tokens: [{symbol: USDC, address: "` + solMint + `", decimals: 6}]
indexer: {health_addr: ":1", log_level: info}
storage:
  redis: {redis_addr: "r:1"}
  database: {database_host: d}
  vault: {enabled: true, address: "` + addr + `", token: "` + token + `"}
wallet:
  master: {secret_path: nora/master-wallet, mnemonic_field: mnemonic}
`
}

func TestLoadConfig_ResolvesVaultReferencesBeforeValidation(t *testing.T) {
	srv := vaultServer(t)
	cfg, err := LoadConfig(writeCfg(t, cfgWithVault(srv.URL, "tok")))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Chain.Chains["base"].RPC.HTTP; got != "https://base.example/v2/BASE-KEY" {
		t.Errorf("base http = %q", got)
	}
	if got := cfg.Chain.Chains["base"].RPC.WSS; got != "wss://base.example/ws/BASE-KEY" {
		t.Errorf("base wss = %q", got)
	}
	// A value that is *only* a reference must resolve before the URL check runs.
	if got := cfg.Chain.Chains["solana"].RPC.HTTP; got != "https://sol.example/?api-key=SOL-KEY" {
		t.Errorf("solana http = %q", got)
	}
}

func TestLoadConfig_ParsesMasterWalletSection(t *testing.T) {
	srv := vaultServer(t)
	cfg, err := LoadConfig(writeCfg(t, cfgWithVault(srv.URL, "tok")))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Wallet.Master
	if !m.Configured() || m.SecretPath != "nora/master-wallet" || m.MnemonicField != "mnemonic" || m.PrivateKeyField != "" {
		t.Errorf("master = %+v", m)
	}
	if (MasterWalletConfig{}).Configured() {
		t.Error("empty section must not count as configured")
	}
}

func TestLoadConfig_VaultFailureNeverLeaksSecrets(t *testing.T) {
	srv := vaultServer(t)
	_, err := LoadConfig(writeCfg(t, cfgWithVault(srv.URL, "wrong-token")))
	if err == nil || !strings.Contains(err.Error(), "vault secrets") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong-token") {
		t.Errorf("error leaks the vault token: %v", err)
	}
}

func TestLoadConfig_VaultDisabledLeavesReferencesAndFailsValidationClearly(t *testing.T) {
	srv := vaultServer(t)
	cfg := strings.Replace(cfgWithVault(srv.URL, "tok"), "enabled: true", "enabled: false", 1)
	_, err := LoadConfig(writeCfg(t, cfg))
	if err == nil || !strings.Contains(err.Error(), "rpc.http") {
		t.Errorf("err = %v; an unresolved reference should be reported as a bad rpc url", err)
	}
}

func TestOpenVault_RequiresEnabled(t *testing.T) {
	var c AppConfig
	if _, err := c.OpenVault(context.Background()); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("err = %v", err)
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://eth-mainnet.g.alchemy.com/v2/SECRETKEY", "https://eth-mainnet.g.alchemy.com"},
		{"https://devnet.helius-rpc.com/?api-key=SECRETKEY", "https://devnet.helius-rpc.com"},
		{"wss://user:pass@node.example:8546/ws", "wss://node.example:8546"},
		{"not a url", "<redacted>"},
		{"", "<redacted>"},
	}
	for _, tt := range tests {
		got := RedactURL(tt.in)
		if got != tt.want || strings.Contains(got, "SECRETKEY") || strings.Contains(got, "pass") {
			t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRPCValidateErrorsDoNotEchoCredentials(t *testing.T) {
	err := RPC{HTTP: "ftp://node.example/v2/SECRETKEY"}.Validate()
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("err = %v", err)
	}
	err = RPC{HTTP: "https://ok.example", WSS: "http://node.example/ws/SECRETKEY"}.Validate()
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("err = %v", err)
	}
}
