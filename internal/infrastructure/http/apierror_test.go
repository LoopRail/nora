package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/logger"
)

// lockedBuffer is a log sink that is safe to share with the logger.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// captureLogs routes the global logger into a buffer for the test.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := logger.Get()
	logger.SetGlobal(logger.New(logger.Config{Level: logger.LevelDebug, Writers: []io.Writer{buf}, JSON: true}))
	t.Cleanup(func() { logger.SetGlobal(prev) })
	return buf
}

func TestClassify_EveryDomainErrorHasAnExplicitMapping(t *testing.T) {
	for _, s := range domain.Sentinels() {
		c := Classify(s)
		if c.Code == "internal" {
			t.Errorf("%q has no API mapping: add it to the rules in apierror.go", s)
		}
	}
}

func TestClassify_StatusesAndCodes(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
		alarm  bool
	}{
		{domain.ErrInvalid, 400, "invalid_request", false},
		{domain.ErrNotFound, 404, "not_found", false},
		{domain.ErrUnknownWallet, 404, "unknown_wallet", false},
		{domain.ErrAlreadyExists, 409, "already_exists", false},
		{domain.ErrMasterRetired, 409, "master_retired", false},
		{domain.ErrNoIndexAvailable, 409, "no_index_available", true},
		{domain.ErrTransferFinal, 409, "transfer_final", false},
		{domain.ErrTransferDropped, 409, "transfer_dropped", false},
		{domain.ErrTransferMismatch, 409, "transfer_mismatch", true},
		{domain.ErrChainNotActive, 500, "chain_not_active", true},
		{context.Canceled, 499, "request_cancelled", false},
		{context.DeadlineExceeded, 504, "timeout", false},
		{errors.New("pq: connection refused"), 500, "internal", true},
		{nil, 500, "internal", true},
	}
	for _, tt := range tests {
		c := Classify(tt.err)
		if c.Status != tt.status || c.Code != tt.code || c.Alarm != tt.alarm {
			t.Errorf("Classify(%v) = %d %s alarm=%v, want %d %s alarm=%v", tt.err, c.Status, c.Code, c.Alarm, tt.status, tt.code, tt.alarm)
		}
	}
}

func TestClassify_FindsTheSentinelThroughWrappingAndJoins(t *testing.T) {
	wrapped := fmt.Errorf("fetching wallet: %w", fmt.Errorf("%w: wallet 7f3a", domain.ErrNotFound))
	if c := Classify(wrapped); c.Code != "not_found" {
		t.Errorf("wrapped: %+v", c)
	}
	joined := errors.Join(errors.New("rollback failed"), fmt.Errorf("%w: x", domain.ErrAlreadyExists))
	if c := Classify(joined); c.Code != "already_exists" {
		t.Errorf("joined: %+v", c)
	}
	// A cancelled request is the client's doing, even if a database error wraps it.
	if c := Classify(fmt.Errorf("query: %w", context.Canceled)); c.Code != "request_cancelled" {
		t.Errorf("cancelled: %+v", c)
	}
}

func TestClassify_MessageIsTheDetailAfterTheSentinel(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: master wallet 7f3a", domain.ErrNotFound), "master wallet 7f3a"},
		{fmt.Errorf("creating: %w: wallet needs an owner", domain.ErrInvalid), "wallet needs an owner"},
		{domain.ErrNotFound, "not found"}, // nothing more specific to say
		{fmt.Errorf("%w: ", domain.ErrNotFound), "not found"},
	}
	for _, tt := range tests {
		if got := Classify(tt.err).Message; got != tt.want {
			t.Errorf("message = %q, want %q", got, tt.want)
		}
	}
}

func TestWriteError_ShapeHeadersAndRequestID(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/wallets/x", nil)
	req.Header.Set("X-Request-Id", "req-123")
	WriteError(rec, req, fmt.Errorf("%w: wallet x", domain.ErrNotFound))

	if rec.Code != 404 {
		t.Errorf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("content-type = %q", ct)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing nosniff")
	}
	var body ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body)
	}
	if body.Error.Code != "not_found" || body.Error.Message != "wallet x" || body.Error.RequestID != "req-123" {
		t.Errorf("body = %+v", body)
	}

	// Without a request id the field is left out, not sent empty.
	rec = httptest.NewRecorder()
	WriteError(rec, httptest.NewRequest("GET", "/", nil), domain.ErrInvalid)
	if strings.Contains(rec.Body.String(), "request_id") {
		t.Errorf("request_id should be omitted: %s", rec.Body)
	}
}

func TestWriteError_NeverLeaksInternalDetail(t *testing.T) {
	logs := captureLogs(t)
	secrets := []string{
		"dial tcp 10.0.3.7:5432: password authentication failed for user nora_admin",
		`pq: relation "wallets" does not exist`,
		"vault token s.AbCdEf123 rejected",
	}
	for _, s := range secrets {
		rec := httptest.NewRecorder()
		WriteError(rec, httptest.NewRequest("POST", "/v1/wallets", nil), errors.New(s))
		if rec.Code != 500 {
			t.Errorf("status = %d", rec.Code)
		}
		for _, part := range []string{"10.0.3.7", "nora_admin", "wallets", "s.AbCdEf123", "vault", "password"} {
			if strings.Contains(rec.Body.String(), part) {
				t.Errorf("response leaks %q: %s", part, rec.Body)
			}
		}
		if !strings.Contains(rec.Body.String(), `"internal"`) {
			t.Errorf("body = %s", rec.Body)
		}
	}
	// The operator, however, gets the full text.
	if !strings.Contains(logs.String(), "password authentication failed") {
		t.Errorf("the real error must be logged for the operator, log = %q", logs.String())
	}
}

func TestWriteError_LogsAlarmsOnly(t *testing.T) {
	logs := captureLogs(t)
	quiet := []error{
		fmt.Errorf("%w: x", domain.ErrNotFound), fmt.Errorf("%w: x", domain.ErrInvalid),
		fmt.Errorf("%w: x", domain.ErrAlreadyExists), context.Canceled,
	}
	for _, e := range quiet {
		WriteError(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), e)
	}
	if logs.String() != "" {
		t.Errorf("a client mistake must not be logged as an error: %s", logs.String())
	}

	WriteError(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/transfers", nil), fmt.Errorf("%w: 0xabc on chain 1", domain.ErrChainNotActive))
	for _, want := range []string{"chain_not_active", "/v1/transfers", "0xabc on chain 1"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("alarm log missing %q: %s", want, logs.String())
		}
	}
}

func TestInvalid_IsABadRequestWithItsText(t *testing.T) {
	err := Invalid("limit must be between %d and %d", 1, 100)
	c := Classify(err)
	if c.Status != 400 || c.Code != "invalid_request" || c.Message != "limit must be between 1 and 100" || c.Alarm {
		t.Errorf("%+v", c)
	}
}

func TestNotFoundAndMethodNotAllowedHandlers(t *testing.T) {
	rec := httptest.NewRecorder()
	NotFoundHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/nope", nil))
	var body ErrorBody
	json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 404 || body.Error.Code != "not_found" || !strings.Contains(body.Error.Message, "GET /nope") {
		t.Errorf("not found: %d %+v", rec.Code, body)
	}

	rec = httptest.NewRecorder()
	MethodNotAllowedHandler("GET", "POST").ServeHTTP(rec, httptest.NewRequest("DELETE", "/v1/wallets", nil))
	body = ErrorBody{}
	json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 405 || rec.Header().Get("Allow") != "GET, POST" || body.Error.Code != "method_not_allowed" {
		t.Errorf("method not allowed: %d allow=%q %+v", rec.Code, rec.Header().Get("Allow"), body)
	}
}

func TestRecover_TurnsAPanicIntoAStandardResponse(t *testing.T) {
	logs := captureLogs(t)
	h := Recover(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) {
		panic("index out of range [5] with token s.TOPSECRET")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/boom", nil))

	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"internal"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "TOPSECRET") || strings.Contains(rec.Body.String(), "index out of range") {
		t.Errorf("the panic value leaked to the client: %s", rec.Body)
	}
	if !strings.Contains(logs.String(), "index out of range") {
		t.Errorf("the panic must be logged: %s", logs.String())
	}

	// A handler that does not panic is untouched.
	ok := Recover(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(204) }))
	rec = httptest.NewRecorder()
	ok.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 204 {
		t.Errorf("status = %d", rec.Code)
	}
}

func TestRecover_LetsTheSanctionedAbortThrough(t *testing.T) {
	h := Recover(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { panic(nethttp.ErrAbortHandler) }))
	defer func() {
		if r := recover(); r != nethttp.ErrAbortHandler {
			t.Errorf("recovered %v, want ErrAbortHandler to propagate", r)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	t.Error("the abort must propagate")
}
