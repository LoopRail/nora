package http

import (
	"context"
	"encoding/json"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*HealthServer, *StatusRegistry) {
	t.Helper()
	reg := NewStatusRegistry()
	reg.Register("base", 8453, "evm")
	reg.SetScanning(8453, 120, 100)
	return NewHealthServer("127.0.0.1:0", nil, reg, "mainnet", "prod"), reg
}

func TestHealthEndpoint(t *testing.T) {
	h, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.handleHealth(rec, httptest.NewRequest("GET", "/health", nil))

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["network"] != "mainnet" || body["env"] != "prod" {
		t.Errorf("body = %v", body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type = %q", ct)
	}
}

func TestAPIStatusEndpoint(t *testing.T) {
	h, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.handleAPIStatus(rec, httptest.NewRequest("GET", "/api/status", nil))

	var body struct {
		Network string        `json:"network"`
		Chains  []ChainStatus `json:"chains"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Network != "mainnet" || len(body.Chains) != 1 {
		t.Fatalf("body = %+v", body)
	}
	if c := body.Chains[0]; c.BlocksBehind != 20 || c.HeadBlock != 120 {
		t.Errorf("chain = %+v", c)
	}
}

func TestChainsHTML_RendersCards(t *testing.T) {
	h, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.handleChainsHTML(rec, httptest.NewRequest("GET", "/api/chains", nil))

	body := rec.Body.String()
	for _, want := range []string{"base", "chain 8453", "120", "100"} {
		if !strings.Contains(body, want) {
			t.Errorf("chains html missing %q:\n%s", want, body)
		}
	}
}

func TestChainsHTML_EmptyState(t *testing.T) {
	h := NewHealthServer("", nil, NewStatusRegistry(), "testnet", "dev")
	rec := httptest.NewRecorder()
	h.handleChainsHTML(rec, httptest.NewRequest("GET", "/api/chains", nil))
	if !strings.Contains(rec.Body.String(), "no chains configured") {
		t.Errorf("body = %q", rec.Body.String())
	}
}

func TestDashboard_ServesIndexAnd404sOtherPaths(t *testing.T) {
	h, _ := newTestServer(t)

	rec := httptest.NewRecorder()
	h.handleDashboard(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != nethttp.StatusOK || !strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
		t.Errorf("index: %d %q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.handleDashboard(rec, httptest.NewRequest("GET", "/nope", nil))
	if rec.Code != nethttp.StatusNotFound {
		t.Errorf("unknown path status = %d, want 404", rec.Code)
	}
}

func TestStart_ServesAndShutsDownOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	h := NewHealthServer(addr, nil, NewStatusRegistry(), "testnet", "dev")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Start(ctx) }()

	var resp *nethttp.Response
	for i := 0; i < 50; i++ {
		resp, err = nethttp.Get("http://" + addr + "/health")
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("server never came up: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start returned %v after cancel", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("server did not shut down")
	}
}

// newRunningServer starts the real server on a free port and returns its base URL.
func newRunningServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	h := NewHealthServer(addr, nil, NewStatusRegistry(), "testnet", "dev")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	for i := 0; i < 100; i++ {
		if resp, err := nethttp.Get("http://" + addr + "/health"); err == nil {
			resp.Body.Close()
			return "http://" + addr
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("server never came up")
	return ""
}
