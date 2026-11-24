package infisical

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LoopRail/nora/pkg/vault"
)

func TestImplementsVaultReader(t *testing.T) {
	var _ vault.Reader = (*Client)(nil)
}

func TestList_SendsTheDocumentedRequest(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/nora": folder(sec("A", "1"))})
	c, err := New(ctx(t), tokenCfg(f))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSecret(ctx(t), "nora"); err != nil { // no leading slash: normalised
		t.Fatal(err)
	}

	r := f.requests("/api/v4/secrets")[0]
	if r.Method != "GET" || r.Auth != "Bearer static-token" {
		t.Errorf("method=%s auth=%q", r.Method, r.Auth)
	}
	want := map[string]string{
		"projectId": "proj_1", "environment": "prod", "secretPath": "/nora",
		"viewSecretValue": "true", "expandSecretReferences": "true", "includeImports": "true",
	}
	for k, v := range want {
		if got := r.Query[k]; len(got) != 1 || got[0] != v {
			t.Errorf("query %s = %v, want %s", k, got, v)
		}
	}
	if len(f.requests("/api/v1/auth/universal-auth/login")) != 0 {
		t.Error("a static token must not trigger a login")
	}
}

func TestReaderSemantics(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/app": folder(sec("DB_PASSWORD", "hunter2"), sec("PORT", "5432"))})
	c, _ := New(ctx(t), tokenCfg(f))

	all, err := c.GetSecret(ctx(t), "/app")
	if err != nil || len(all) != 2 || all["DB_PASSWORD"] != "hunter2" {
		t.Errorf("GetSecret = %v, %v", all, err)
	}
	if v, err := c.GetSecretValue(ctx(t), "/app", "PORT"); err != nil || v != "5432" {
		t.Errorf("GetSecretValue = %q, %v", v, err)
	}
	if _, err := c.GetSecretValue(ctx(t), "/app", "MISSING"); !errors.Is(err, vault.ErrKeyNotFound) {
		t.Errorf("missing key err = %v, want ErrKeyNotFound", err)
	}
	if _, err := c.GetSecret(ctx(t), "/nope"); !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("missing folder err = %v, want ErrNotFound", err)
	}
	if _, err := c.GetSecretValue(ctx(t), "/nope", "X"); !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("missing folder (value) err = %v, want ErrNotFound", err)
	}
}

func TestIsUsableThroughTheVaultReaderInterface(t *testing.T) {
	// The reference resolver written for HashiCorp Vault works unchanged.
	f := newFake(t, map[string]map[string]any{"/rpc": folder(sec("BASE", "https://base.example/KEY"))})
	c, _ := New(ctx(t), tokenCfg(f))
	got, err := vault.ResolveRefs(ctx(t), c, "url=vault:/rpc#BASE")
	if err != nil || got != "url=https://base.example/KEY" {
		t.Errorf("ResolveRefs = %q, %v", got, err)
	}
}

func TestImports_MergeWithOwnSecretsWinning(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": {
		"secrets": []any{sec("OWN", "own"), sec("SHARED", "from-folder")},
		"imports": []any{
			map[string]any{"secretPath": "/a", "environment": "prod", "secrets": []any{sec("SHARED", "import-a"), sec("ONLY_A", "a"), sec("DUP", "a")}},
			map[string]any{"secretPath": "/b", "environment": "prod", "secrets": []any{sec("ONLY_B", "b"), sec("DUP", "b")}},
		},
	}})
	c, _ := New(ctx(t), tokenCfg(f))
	got, err := c.GetSecret(ctx(t), "/")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"OWN": "own", "SHARED": "from-folder", "ONLY_A": "a", "ONLY_B": "b", "DUP": "b"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %s (own beats imports; the later import beats the earlier)", k, got[k], v)
		}
	}
}

func TestHiddenValuesAreAnErrorNotAnEmptyString(t *testing.T) {
	hidden := sec("API_KEY", "")
	hidden["secretValueHidden"] = true
	f := newFake(t, map[string]map[string]any{"/": folder(sec("OK", "1"), hidden)})
	c, _ := New(ctx(t), tokenCfg(f))
	_, err := c.GetSecret(ctx(t), "/")
	if err == nil || !strings.Contains(err.Error(), "API_KEY") || !strings.Contains(err.Error(), "hidden") {
		t.Errorf("err = %v; exporting an empty value would be a silent misconfiguration", err)
	}
}

func TestUniversalAuth_LoginAtStartupAndBearerOnRequests(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": folder(sec("A", "1"))})
	cfg := uaCfg(f)
	cfg.OrganizationSlug = "acme"
	c, err := New(ctx(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	login := f.requests("/api/v1/auth/universal-auth/login")
	if len(login) != 1 || login[0].Method != "POST" || login[0].Body["clientId"] != "cid" || login[0].Body["organizationSlug"] != "acme" {
		t.Fatalf("login = %+v", login)
	}
	if _, err := c.GetSecret(ctx(t), "/"); err != nil {
		t.Fatal(err)
	}
	if got := f.requests("/api/v4/secrets")[0].Auth; got != "Bearer "+f.issued[0] {
		t.Errorf("auth = %q, want the token from login", got)
	}
}

func TestUniversalAuth_BadCredentialsFailAtStartupWithoutLeaking(t *testing.T) {
	f := newFake(t, nil)
	cfg := uaCfg(f)
	cfg.ClientSecret = "WRONG-SECRET"
	_, err := New(ctx(t), cfg)
	if err == nil || !strings.Contains(err.Error(), "login failed") || !strings.Contains(err.Error(), "req-login") {
		t.Errorf("err = %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "WRONG-SECRET") {
		t.Error("error leaks the client secret")
	}
}

func TestUniversalAuth_RenewsTheTokenOnceWhenItExpires(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": folder(sec("A", "1"))})
	c, _ := New(ctx(t), uaCfg(f))
	f.expire(f.issued[0])

	if _, err := c.GetSecret(ctx(t), "/"); err != nil {
		t.Fatalf("read after expiry: %v", err)
	}
	if f.logins != 2 {
		t.Errorf("logins = %d, want a second login", f.logins)
	}
}

func TestStaticTokenIsNotRenewed(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": folder(sec("A", "1"))})
	c, _ := New(ctx(t), tokenCfg(f))
	f.expire("static-token")
	if _, err := c.GetSecret(ctx(t), "/"); err == nil {
		t.Fatal("expected an auth error")
	}
	if n := len(f.requests("/api/v1/auth/universal-auth/login")); n != 0 {
		t.Errorf("%d login attempts; a static token has nothing to renew with", n)
	}
}

func TestRetries(t *testing.T) {
	fastRetries(t)
	for name, status := range map[string]int{"429": 429, "502": 502, "503": 503, "504": 504} {
		f := newFake(t, map[string]map[string]any{"/": folder(sec("A", "1"))})
		attempts := 0
		f.override = func(w http.ResponseWriter, r req) bool {
			if r.Path != "/api/v4/secrets" {
				return false
			}
			attempts++
			if attempts < 3 {
				writeErr(w, status, "RateLimitExceeded", "Rate limit exceeded. Please try again in 1 seconds", "req-x")
				return true
			}
			return false
		}
		c, _ := New(ctx(t), tokenCfg(f))
		if _, err := c.GetSecret(ctx(t), "/"); err != nil || attempts != 3 {
			t.Errorf("%s: err=%v attempts=%d, want success on the 3rd", name, err, attempts)
		}
	}
}

func TestRateLimitWaitIsParsedAndCapped(t *testing.T) {
	if got := rateLimitWait("Rate limit exceeded. Please try again in 42 seconds"); got.Seconds() != 42 {
		t.Errorf("wait = %v", got)
	}
	if rateLimitWait("no hint here") != 0 || rateLimitWait("") != 0 {
		t.Error("no hint must mean 0")
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	fastRetries(t)
	f := newFake(t, map[string]map[string]any{})
	c, _ := New(ctx(t), tokenCfg(f))
	_, err := c.GetSecret(ctx(t), "/missing")
	if !errors.Is(err, vault.ErrNotFound) || len(f.requests("/api/v4/secrets")) != 1 {
		t.Errorf("err=%v attempts=%d", err, len(f.requests("/api/v4/secrets")))
	}
}

func TestErrorParsing(t *testing.T) {
	tests := []struct {
		body             string
		code, msg, reqID string
	}{
		{`{"reqId":"r1","statusCode":404,"message":"nope","error":"NotFound"}`, "NotFound", "nope", "r1"},
		{`{"reqId":"r2","statusCode":422,"message":["a is required","b is invalid"],"error":"ValidationFailure"}`, "ValidationFailure", "a is required; b is invalid", "r2"},
		{`plain text`, "", "plain text", ""},
		{``, "", "", ""},
	}
	for _, tt := range tests {
		e := parseError(400, []byte(tt.body))
		if e.Code != tt.code || e.Message != tt.msg || e.RequestID != tt.reqID {
			t.Errorf("%q -> %+v", tt.body, e)
		}
	}
	e := &Error{StatusCode: 403, Code: "PermissionDenied", Message: "no", RequestID: "r9"}
	if got := e.Error(); got != "infisical: HTTP 403 PermissionDenied: no (request r9)" {
		t.Errorf("Error() = %q", got)
	}
	long := strings.Repeat("x", 3000)
	if len(parseError(500, []byte(long)).Message) > 210 {
		t.Error("long bodies must be truncated")
	}
}

func TestOnlyA404MapsToErrNotFound(t *testing.T) {
	if !errors.Is(&Error{StatusCode: 404}, vault.ErrNotFound) {
		t.Error("404 should match vault.ErrNotFound")
	}
	if errors.Is(&Error{StatusCode: 403}, vault.ErrNotFound) || errors.Is(&Error{StatusCode: 500}, vault.ErrNotFound) {
		t.Error("only 404 maps to not-found")
	}
}

func TestEnvMergesFoldersLaterWins(t *testing.T) {
	f := newFake(t, map[string]map[string]any{
		"/base":  folder(sec("A", "base-a"), sec("B", "base-b")),
		"/local": folder(sec("B", "local-b"), sec("C", "local-c")),
	})
	cfg := tokenCfg(f)
	cfg.SecretPaths = []string{"/base", "local/"}
	c, _ := New(ctx(t), cfg)

	got, err := c.Env(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "map[A:base-a B:local-b C:local-c]" {
		t.Errorf("env = %v", got)
	}

	cfg.SecretPaths = []string{"/base", "/missing"}
	c, _ = New(ctx(t), cfg)
	if _, err := c.Env(ctx(t)); err == nil || !strings.Contains(err.Error(), "/missing") {
		t.Errorf("a missing folder must fail the whole load and name the folder, got %v", err)
	}
}

func TestDefaultsToTheRootFolderAndDevEnvironment(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": folder(sec("A", "1"))})
	c, _ := New(ctx(t), Config{Domain: f.srv.URL, ProjectID: "p", Token: "static-token"})
	if _, err := c.Env(ctx(t)); err != nil {
		t.Fatal(err)
	}
	q := f.requests("/api/v4/secrets")[0].Query
	if q["secretPath"][0] != "/" || q["environment"][0] != "dev" {
		t.Errorf("query = %v", q)
	}
}

func TestMalformedResponseIsADecodeError(t *testing.T) {
	f := newFake(t, nil)
	f.override = func(w http.ResponseWriter, r req) bool {
		if r.Path == "/api/v4/secrets" {
			_, _ = w.Write([]byte("<html>"))
			return true
		}
		return false
	}
	c, _ := New(ctx(t), tokenCfg(f))
	if _, err := c.GetSecret(ctx(t), "/"); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("err = %v", err)
	}
}
