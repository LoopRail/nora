package infisical

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type req struct {
	Method string
	Path   string
	Query  map[string][]string
	Auth   string
	Body   map[string]any
}

// fakeInfisical serves Universal Auth login and GET /api/v4/secrets.
type fakeInfisical struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	folders  map[string]map[string]any // secretPath -> {"secrets": [...], "imports": [...]}
	valid    map[string]bool           // accepted bearer tokens
	logins   int
	issued   []string
	reqs     []req
	override func(w http.ResponseWriter, r req) bool // return true if handled
}

func newFake(t *testing.T, folders map[string]map[string]any) *fakeInfisical {
	t.Helper()
	f := &fakeInfisical{t: t, folders: folders, valid: map[string]bool{"static-token": true}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeInfisical) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	rec := req{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Auth: r.Header.Get("Authorization"), Body: body}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, rec)
	if f.override != nil && f.override(w, rec) {
		return
	}

	if r.URL.Path == "/api/v1/auth/universal-auth/login" {
		if body["clientId"] != "cid" || body["clientSecret"] != "csecret" {
			writeErr(w, 401, "UnauthorizedError", "Invalid credentials", "req-login")
			return
		}
		f.logins++
		tok := "access-token-" + string(rune('0'+f.logins))
		f.valid[tok] = true
		f.issued = append(f.issued, tok)
		writeJSON(w, 200, map[string]any{"accessToken": tok, "expiresIn": 7200, "accessTokenMaxTTL": 43200, "tokenType": "Bearer"})
		return
	}

	if r.URL.Path == "/api/v4/secrets" {
		if !f.valid[strings.TrimPrefix(rec.Auth, "Bearer ")] {
			writeErr(w, 401, "UnauthorizedError", "Token missing or invalid", "req-auth")
			return
		}
		folder, ok := f.folders[r.URL.Query().Get("secretPath")]
		if !ok {
			writeErr(w, 404, "NotFound", "Folder with path not found", "req-404")
			return
		}
		writeJSON(w, 200, folder)
		return
	}
	w.WriteHeader(404)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg, id string) {
	writeJSON(w, status, map[string]any{"reqId": id, "statusCode": status, "message": msg, "error": code})
}

func (f *fakeInfisical) requests(path string) []req {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []req
	for _, r := range f.reqs {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeInfisical) expire(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid[token] = false
}

func sec(key, value string) map[string]any {
	return map[string]any{"secretKey": key, "secretValue": value, "secretValueHidden": false, "type": "shared"}
}

func folder(secrets ...map[string]any) map[string]any {
	return map[string]any{"secrets": secrets, "imports": []any{}}
}

func tokenCfg(f *fakeInfisical) Config {
	return Config{Domain: f.srv.URL, ProjectID: "proj_1", Environment: "prod", Token: "static-token"}
}

func uaCfg(f *fakeInfisical) Config {
	return Config{Domain: f.srv.URL, ProjectID: "proj_1", Environment: "prod", ClientID: "cid", ClientSecret: "csecret"}
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func fastRetries(t *testing.T) {
	t.Helper()
	oldB, oldW := retryBackoff, maxRateLimitWait
	retryBackoff, maxRateLimitWait = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { retryBackoff, maxRateLimitWait = oldB, oldW })
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}
