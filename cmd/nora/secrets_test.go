package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// infisicalStub serves Universal Auth login and GET /api/v4/secrets.
type infisicalStub struct {
	srv *httptest.Server

	mu       sync.Mutex
	secrets  map[string]string // everything lives in folder "/"
	token    string
	requests int
}

func newInfisicalStub(t *testing.T, token string, secrets map[string]string) *infisicalStub {
	t.Helper()
	s := &infisicalStub{secrets: secrets, token: token}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests++
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/universal-auth/login":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["clientId"] != "cid" || body["clientSecret"] != "csecret" {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"reqId":"r","statusCode":401,"message":"bad credentials","error":"UnauthorizedError"}`))
				return
			}
			_, _ = w.Write([]byte(`{"accessToken":"` + s.token + `","expiresIn":7200,"accessTokenMaxTTL":43200,"tokenType":"Bearer"}`))
		case "/api/v4/secrets":
			if r.Header.Get("Authorization") != "Bearer "+s.token {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"reqId":"r","statusCode":401,"message":"invalid token","error":"UnauthorizedError"}`))
				return
			}
			var list []map[string]any
			for k, v := range s.secrets {
				list = append(list, map[string]any{"secretKey": k, "secretValue": v, "secretValueHidden": false, "type": "shared"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"secrets": list, "imports": []any{}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *infisicalStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// cleanEnv guarantees the variables are restored (to unset) after the test, even
// though the code under test sets them with os.Setenv.
func cleanEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

// configUsingEnv is a config whose ledger settings come ONLY from ${VAR}s, so it
// can work only if Infisical's values are in the environment before it loads.
func configUsingEnv(t *testing.T) string {
	t.Helper()
	cfg := `
env: {environment: dev, network: testnet}
server: {port: 8080, host: 127.0.0.1}
chain:
  base_test:
    chain_id: 31337
    network_type: evm
    rpc: {http: "http://127.0.0.1:1"}
    confirmations: 2
    tokens: [{symbol: USDC, address: "` + testUSDC + `", decimals: 6}]
indexer: {health_addr: "127.0.0.1:0", log_level: error}
storage:
  redis: {redis_addr: "127.0.0.1:1"}
  database: {database_host: localhost}
ledger:
  enabled: true
  host: ${NORA_E2E_LEDGER_HOST:-http://unset.invalid:1}
  api_key: ${NORA_E2E_LEDGER_KEY:-}
  customer_ledger_id: ${NORA_E2E_LEDGER_ID:-}
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setInfisicalEnv(t *testing.T, s *infisicalStub, extra map[string]string) {
	t.Helper()
	t.Setenv("INFISICAL_ENABLED", "true")
	t.Setenv("INFISICAL_DOMAIN", s.srv.URL)
	t.Setenv("INFISICAL_PROJECT_ID", "proj_1")
	t.Setenv("INFISICAL_ENVIRONMENT", "dev")
	t.Setenv("INFISICAL_TOKEN", s.token)
	for k, v := range extra {
		t.Setenv(k, v)
	}
	cleanEnv(t, "NORA_E2E_LEDGER_HOST", "NORA_E2E_LEDGER_KEY", "NORA_E2E_LEDGER_ID")
}

func TestInfisical_SecretsReachTheConfigBeforeItLoads(t *testing.T) {
	blnk := (&blnkStub{wantKey: "ledger-secret", ledgers: map[string]string{"ldg_1": "Customer Wallets"}}).serve(t)
	inf := newInfisicalStub(t, "tok", map[string]string{
		"NORA_E2E_LEDGER_HOST": blnk.URL, "NORA_E2E_LEDGER_KEY": "ledger-secret", "NORA_E2E_LEDGER_ID": "ldg_1",
	})
	setInfisicalEnv(t, inf, nil)

	out, errOut, err := runWallet(t, configUsingEnv(t), "ledger", "check")
	if err != nil {
		t.Fatalf("err = %v\nstderr: %s", err, errOut)
	}
	if !strings.Contains(out, "ledger: ldg_1 (Customer Wallets)") {
		t.Errorf("the config did not see Infisical's values; stdout:\n%s", out)
	}
	if strings.Contains(out+errOut, "ledger-secret") {
		t.Error("a secret value leaked into command output")
	}
	if !strings.Contains(errOut, "loaded secrets from infisical") {
		t.Errorf("expected a log line on stderr, got %q", errOut)
	}
}

func TestInfisical_IsOffByDefault(t *testing.T) {
	inf := newInfisicalStub(t, "tok", map[string]string{"NORA_E2E_LEDGER_HOST": "http://x"})
	t.Setenv("INFISICAL_DOMAIN", inf.srv.URL)
	t.Setenv("INFISICAL_PROJECT_ID", "proj_1")
	t.Setenv("INFISICAL_TOKEN", "tok")
	cleanEnv(t, "INFISICAL_ENABLED", "NORA_E2E_LEDGER_HOST", "NORA_E2E_LEDGER_KEY", "NORA_E2E_LEDGER_ID")

	_, _, err := runWallet(t, configUsingEnv(t), "ledger", "check")
	if err == nil {
		t.Fatal("without Infisical the placeholder host cannot work")
	}
	if inf.count() != 0 {
		t.Errorf("Infisical was contacted %d times although it was not enabled", inf.count())
	}
}

func TestInfisical_EnabledByFlag(t *testing.T) {
	blnk := (&blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "L"}}).serve(t)
	inf := newInfisicalStub(t, "tok", map[string]string{"NORA_E2E_LEDGER_HOST": blnk.URL, "NORA_E2E_LEDGER_KEY": "k", "NORA_E2E_LEDGER_ID": "ldg_1"})
	setInfisicalEnv(t, inf, map[string]string{"INFISICAL_ENABLED": ""}) // not enabled via env...
	os.Unsetenv("INFISICAL_ENABLED")

	if _, _, err := runWallet(t, configUsingEnv(t), "ledger", "check", "--infisical"); err != nil { // ...but via the flag
		t.Errorf("--infisical did not enable it: %v", err)
	}
}

func TestInfisical_ExistingEnvironmentWinsUnlessOverridden(t *testing.T) {
	good := (&blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "From Infisical"}}).serve(t)
	other := (&blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "From Shell"}}).serve(t)
	inf := newInfisicalStub(t, "tok", map[string]string{"NORA_E2E_LEDGER_HOST": good.URL, "NORA_E2E_LEDGER_KEY": "k", "NORA_E2E_LEDGER_ID": "ldg_1"})

	setInfisicalEnv(t, inf, nil)
	t.Setenv("NORA_E2E_LEDGER_HOST", other.URL) // already set in the shell
	out, _, err := runWallet(t, configUsingEnv(t), "ledger", "check")
	if err != nil || !strings.Contains(out, "From Shell") {
		t.Fatalf("existing env must win by default; out=%q err=%v", out, err)
	}

	setInfisicalEnv(t, inf, map[string]string{"INFISICAL_OVERRIDE_ENV": "true"})
	t.Setenv("NORA_E2E_LEDGER_HOST", other.URL)
	out, _, err = runWallet(t, configUsingEnv(t), "ledger", "check")
	if err != nil || !strings.Contains(out, "From Infisical") {
		t.Fatalf("INFISICAL_OVERRIDE_ENV must let Infisical win; out=%q err=%v", out, err)
	}
}

func TestInfisical_FailsClosedAndNeverLoadsTheConfig(t *testing.T) {
	blnk := (&blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "L"}}).serve(t)
	inf := newInfisicalStub(t, "right-token", map[string]string{"NORA_E2E_LEDGER_HOST": blnk.URL, "NORA_E2E_LEDGER_KEY": "k", "NORA_E2E_LEDGER_ID": "ldg_1"})
	setInfisicalEnv(t, inf, map[string]string{"INFISICAL_TOKEN": "WRONG-TOKEN-VALUE"})

	out, errOut, err := runWallet(t, configUsingEnv(t), "ledger", "check")
	if err == nil || !strings.Contains(err.Error(), "infisical") {
		t.Fatalf("err = %v; a failing secrets source must stop startup", err)
	}
	if strings.Contains(out+errOut+err.Error(), "WRONG-TOKEN-VALUE") {
		t.Error("the Infisical token leaked")
	}
	if strings.Contains(out, "health:") {
		t.Error("the command ran with missing secrets instead of failing")
	}
}

func TestInfisical_UniversalAuthAndCredentialScrubbing(t *testing.T) {
	blnk := (&blnkStub{wantKey: "k", ledgers: map[string]string{"ldg_1": "L"}}).serve(t)
	inf := newInfisicalStub(t, "ua-token", map[string]string{"NORA_E2E_LEDGER_HOST": blnk.URL, "NORA_E2E_LEDGER_KEY": "k", "NORA_E2E_LEDGER_ID": "ldg_1"})
	setInfisicalEnv(t, inf, map[string]string{
		"INFISICAL_UNIVERSAL_AUTH_CLIENT_ID":     "cid",
		"INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET": "csecret",
		"INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN":  "",
	})
	os.Unsetenv("INFISICAL_TOKEN") // universal auth only
	os.Unsetenv("INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN")

	if _, _, err := runWallet(t, configUsingEnv(t), "ledger", "check"); err != nil {
		t.Fatalf("universal auth failed: %v", err)
	}
	for _, name := range []string{"INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "INFISICAL_TOKEN", "INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN"} {
		if _, still := os.LookupEnv(name); still {
			t.Errorf("%s is still in the environment after bootstrap", name)
		}
	}
}

func TestInfisical_MisconfigurationIsReportedClearly(t *testing.T) {
	cleanEnv(t, "INFISICAL_TOKEN", "INFISICAL_PROJECT_ID", "INFISICAL_UNIVERSAL_AUTH_CLIENT_ID", "INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET", "INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN")
	t.Setenv("INFISICAL_ENABLED", "true")
	_, _, err := runWallet(t, configUsingEnv(t), "ledger", "check")
	if err == nil || !strings.Contains(err.Error(), "project_id") {
		t.Errorf("err = %v", err)
	}
}
