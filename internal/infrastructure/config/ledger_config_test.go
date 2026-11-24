package config

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func ledgerCfg(ledgerBlock, vaultBlock string) string {
	return `
env: {environment: dev, network: testnet}
server: {port: 1, host: h}
chain:
  base:
    chain_id: 8453
    network_type: evm
    rpc: {http: "https://rpc.example"}
    confirmations: 5
    tokens: [{symbol: USDC, address: "` + evmUSDC + `", decimals: 6}]
indexer: {health_addr: ":1", log_level: info}
storage:
  redis: {redis_addr: "r:1"}
  database: {database_host: d}
` + vaultBlock + `
` + ledgerBlock
}

const plainLedger = `ledger:
  enabled: true
  host: http://blnk:5001
  api_key: plain-key
  timeout_seconds: 12
  customer_ledger_id: ldg_customers
`

func TestLoadConfig_ParsesLedgerSection(t *testing.T) {
	cfg, err := LoadConfig(writeCfg(t, ledgerCfg(plainLedger, "")))
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.Ledger
	if !l.Enabled || l.Host != "http://blnk:5001" || l.APIKey != "plain-key" || l.TimeoutSeconds != 12 || l.CustomerLedgerID != "ldg_customers" {
		t.Errorf("ledger = %+v", l)
	}
}

func TestLoadConfig_LedgerDisabledNeedsNothing(t *testing.T) {
	cfg, err := LoadConfig(writeCfg(t, ledgerCfg("", "")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ledger.Enabled {
		t.Error("ledger must be off unless configured")
	}
	if _, err := cfg.OpenLedger(); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("OpenLedger err = %v", err)
	}
}

func TestLoadConfig_EnabledLedgerIsValidatedAtLoad(t *testing.T) {
	for name, block := range map[string]string{
		"no host":   "ledger:\n  enabled: true\n  api_key: k\n",
		"bare host": "ledger:\n  enabled: true\n  host: blnk:5001\n",
	} {
		_, err := LoadConfig(writeCfg(t, ledgerCfg(block, "")))
		if err == nil || !strings.Contains(err.Error(), "invalid ledger config") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A disabled ledger with junk settings must not block startup.
	if _, err := LoadConfig(writeCfg(t, ledgerCfg("ledger:\n  enabled: false\n  host: junk\n", ""))); err != nil {
		t.Errorf("disabled ledger was validated: %v", err)
	}
}

func TestLoadConfig_LedgerAPIKeyCanBeAVaultReference(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path != "/v1/secret/data/nora/ledger" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"api_key": "KEY-FROM-VAULT"}}})
	}))
	defer srv.Close()

	vaultBlock := "  vault: {enabled: true, address: \"" + srv.URL + "\", token: \"tok\"}"
	ledger := "ledger:\n  enabled: true\n  host: http://blnk:5001\n  api_key: \"vault:nora/ledger#api_key\"\n"
	cfg, err := LoadConfig(writeCfg(t, ledgerCfg(ledger, vaultBlock)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ledger.APIKey != "KEY-FROM-VAULT" {
		t.Errorf("api key = %q, want the value from Vault", cfg.Ledger.APIKey)
	}

	// Missing secret: a clear error that never prints the key reference's value.
	missing := strings.Replace(ledger, "nora/ledger", "nora/nope", 1)
	if _, err := LoadConfig(writeCfg(t, ledgerCfg(missing, vaultBlock))); err == nil || !strings.Contains(err.Error(), "ledger api_key") {
		t.Errorf("err = %v", err)
	}
}

func TestLoadConfig_VaultReferenceWithVaultDisabledIsAClearError(t *testing.T) {
	ledger := "ledger:\n  enabled: true\n  host: http://blnk:5001\n  api_key: \"vault:nora/ledger#api_key\"\n"
	_, err := LoadConfig(writeCfg(t, ledgerCfg(ledger, "")))
	if err == nil || !strings.Contains(err.Error(), "storage.vault is disabled") {
		t.Errorf("err = %v; sending the literal reference as the key would be a silent misconfiguration", err)
	}
}

func TestOpenLedger_BuildsAClientAndRedactsTheKey(t *testing.T) {
	cfg, err := LoadConfig(writeCfg(t, ledgerCfg(plainLedger, "")))
	if err != nil {
		t.Fatal(err)
	}
	c, err := cfg.OpenLedger()
	if err != nil || c == nil {
		t.Fatalf("OpenLedger = %v, %v", c, err)
	}
	for _, s := range []string{cfg.Ledger.String(), sprintAll(cfg.Ledger)} {
		if strings.Contains(s, "plain-key") {
			t.Errorf("api key leaked when the ledger config is printed: %s", s)
		}
	}
}

func sprintAll(v any) string {
	return strings.Join([]string{sprint(v), sprintv(v)}, " ")
}
