package blnk

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"ok", Config{Host: "http://localhost:5001"}, ""},
		{"ok with key", Config{Host: "https://blnk.example", APIKey: "k"}, ""},
		{"no host", Config{}, "host is required"},
		{"bare host", Config{Host: "localhost:5001"}, "full URL"},
		{"negative timeout", Config{Host: "http://x", TimeoutSeconds: -1}, "timeout"},
	}
	for _, tt := range tests {
		_, err := New(tt.cfg)
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestConfigStringRedactsTheAPIKey(t *testing.T) {
	cfg := Config{Host: "http://blnk:5001", APIKey: "SUPER-SECRET-KEY"}
	for _, out := range []string{cfg.String(), cfg.GoString(), sprint(cfg), sprintv(cfg)} {
		if strings.Contains(out, "SUPER-SECRET-KEY") {
			t.Errorf("api key leaked: %s", out)
		}
	}
	if !strings.Contains(cfg.String(), "http://blnk:5001") {
		t.Errorf("host missing: %s", cfg.String())
	}
}

func TestRequestsCarryTheKeyAndUserAgent(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"status": "UP"}))
	c, _ := New(Config{Host: s.srv.URL + "/", APIKey: "k1"}, WithUserAgent("nora/test"))
	if _, err := c.Health(ctx(t)); err != nil {
		t.Fatal(err)
	}
	r := s.last()
	if r.Header.Get("X-Blnk-Key") != "k1" || r.Header.Get("User-Agent") != "nora/test" || r.Header.Get("Accept") != "application/json" {
		t.Errorf("headers = %v", r.Header)
	}
	if r.Path != "/health" {
		t.Errorf("a trailing slash on host must not double up: path = %q", r.Path)
	}
}

func TestNoKeyHeaderWhenNoneConfigured(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"status": "UP"}))
	c := client(t, s, func(c *Config) { c.APIKey = "" })
	if _, err := c.Health(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if _, present := s.last().Header["X-Blnk-Key"]; present {
		t.Error("an empty key must not be sent")
	}
}

func TestContentTypeOnlyWhenThereIsABody(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{}))
	c := client(t, s)
	_, _ = c.Ledgers.List(ctx(t))
	if s.last().Header.Get("Content-Type") != "" {
		t.Error("GET must not set Content-Type")
	}
	_, _ = c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "x"})
	if s.last().Header.Get("Content-Type") != "application/json" {
		t.Error("POST with a body must set Content-Type")
	}
}

func TestHealth(t *testing.T) {
	for _, tt := range []struct {
		body    string
		healthy bool
	}{{"UP", true}, {"up", true}, {"OK", true}, {"DOWN", false}, {"", false}} {
		s := newServer(t, jsonReply(200, map[string]any{"status": tt.body}))
		c := client(t, s)
		err := c.CheckHealth(ctx(t))
		if (err == nil) != tt.healthy {
			t.Errorf("status %q: CheckHealth err = %v, want healthy=%v", tt.body, err, tt.healthy)
		}
	}
	s := newServer(t, rawReply(503, "down"))
	fastRetries(t)
	if err := client(t, s).CheckHealth(ctx(t)); err == nil {
		t.Error("expected an error when the server is unavailable")
	}
}

func TestGETsAreRetriedOnTransientFailures(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{429, 502, 503, 504} {
		var n atomic.Int32
		s := newServer(t, func(w http.ResponseWriter, r recorded) {
			if n.Add(1) < 3 {
				w.WriteHeader(status)
				return
			}
			jsonReply(200, map[string]any{"ledger_id": "ldg_1", "name": "L"})(w, r)
		})
		l, err := client(t, s).Ledgers.Get(ctx(t), "ldg_1")
		if err != nil || l.LedgerID != "ldg_1" {
			t.Errorf("status %d: %v, %v", status, l, err)
		}
		if s.count() != 3 {
			t.Errorf("status %d: attempts = %d, want 3", status, s.count())
		}
	}
}

func TestGETGivesUpAfterTheRetryLimit(t *testing.T) {
	fastRetries(t)
	s := newServer(t, rawReply(503, `{"error":"unavailable"}`))
	_, err := client(t, s).Ledgers.Get(ctx(t), "ldg_1")
	if err == nil || s.count() != maxGetRetries+1 {
		t.Errorf("err = %v, attempts = %d, want %d", err, s.count(), maxGetRetries+1)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 503 {
		t.Errorf("err = %v, want *Error with 503", err)
	}
}

func TestWritesAreNeverRetried(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{429, 500, 502, 503, 504} {
		s := newServer(t, rawReply(status, `{"error":"boom"}`))
		_, _ = client(t, s).Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "x"})
		if s.count() != 1 {
			t.Errorf("status %d: POST attempted %d times; a timed-out write may have been applied", status, s.count())
		}
	}
}

func TestNonTransientClientErrorsAreNotRetried(t *testing.T) {
	fastRetries(t)
	s := newServer(t, rawReply(404, `{"error":"not found"}`))
	_, err := client(t, s).Ledgers.Get(ctx(t), "ldg_missing")
	if !IsNotFound(err) || s.count() != 1 {
		t.Errorf("err = %v, attempts = %d", err, s.count())
	}
}

func TestTransportFailuresRetryGETsButNotPOSTs(t *testing.T) {
	fastRetries(t)
	s := newServer(t, jsonReply(200, map[string]any{}))
	c := client(t, s)
	s.srv.Close() // connection refused from here on

	if _, err := c.Ledgers.Get(ctx(t), "ldg_1"); err == nil {
		t.Error("expected a transport error")
	}
	if _, err := c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "x"}); err == nil {
		t.Error("expected a transport error")
	}
	if s.count() != 0 {
		t.Error("closed server saw requests")
	}
}

func TestContextCancellationStopsRetries(t *testing.T) {
	old := retryBackoff
	retryBackoff = time.Hour
	defer func() { retryBackoff = old }()

	s := newServer(t, rawReply(503, ""))
	c, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := client(t, s).Ledgers.Get(c, "ldg_1"); err == nil {
		t.Fatal("expected an error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("backoff ignored the context")
	}
}

func TestRequestTimeout(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r recorded) { time.Sleep(1500 * time.Millisecond) })
	c := client(t, s, func(c *Config) { c.TimeoutSeconds = 1 })
	start := time.Now()
	if _, err := c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "x"}); err == nil {
		t.Error("expected a timeout")
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("timeout not enforced: %v", time.Since(start))
	}
}

func TestMalformedSuccessBodyIsADecodeError(t *testing.T) {
	s := newServer(t, rawReply(200, "<html>not json</html>"))
	_, err := client(t, s).Ledgers.Get(ctx(t), "ldg_1")
	if err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("err = %v", err)
	}
}

func TestEmptyIDsAreRejectedBeforeAnyRequest(t *testing.T) {
	s := newServer(t, jsonReply(200, []any{}))
	c := client(t, s)
	calls := []func() error{
		func() error { _, err := c.Ledgers.Get(ctx(t), ""); return err },
		func() error { _, err := c.Ledgers.Get(ctx(t), "  "); return err },
		func() error { _, err := c.Balances.Get(ctx(t), "", false); return err },
		func() error { _, err := c.Balances.GetByIndicator(ctx(t), "", "USD"); return err },
		func() error { _, err := c.Balances.GetByIndicator(ctx(t), "@x", ""); return err },
		func() error { _, err := c.Identities.Get(ctx(t), ""); return err },
		func() error { return c.Identities.Update(ctx(t), "", UpdateIdentityRequest{}) },
		func() error { _, err := c.Transactions.Get(ctx(t), ""); return err },
		func() error { _, err := c.Transactions.GetByReference(ctx(t), ""); return err },
		func() error { _, err := c.Transactions.Refund(ctx(t), ""); return err },
		func() error { _, err := c.Transactions.Void(ctx(t), "", InflightOptions{}); return err },
		func() error { _, err := c.BalanceMonitors.Get(ctx(t), ""); return err },
		func() error { _, err := c.UpdateMetadata(ctx(t), "", map[string]any{"a": 1}); return err },
	}
	for i, call := range calls {
		if err := call(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("call %d: err = %v, want ErrInvalidRequest", i, err)
		}
	}
	if s.count() != 0 {
		t.Errorf("%d requests were sent; an empty id would have hit a list endpoint", s.count())
	}
}

func TestIDsAreEscapedInThePath(t *testing.T) {
	s := newServer(t, jsonReply(200, map[string]any{"ledger_id": "x"}))
	c := client(t, s)
	_, _ = c.Ledgers.Get(ctx(t), "a/b ?c")
	if got := s.last().Path; got != "/ledgers/a%2Fb%20%3Fc" {
		t.Errorf("path = %q; ids must not be able to change the route", got)
	}
}

func TestResponseSizeIsBounded(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r recorded) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"name":"`))
		chunk := strings.Repeat("a", 1<<20)
		for i := 0; i < 20; i++ { // 20 MiB > the 16 MiB cap
			_, _ = w.Write([]byte(chunk))
		}
		_, _ = w.Write([]byte(`"}`))
	})
	if _, err := client(t, s).Ledgers.Get(ctx(t), "ldg_1"); err == nil {
		t.Error("an oversized response must not be accepted")
	}
}
