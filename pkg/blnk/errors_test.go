package blnk

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func sprint(a any) string  { return fmt.Sprint(a) }
func sprintv(a any) string { return fmt.Sprintf("%v %+v %#v", a, a, a) }

func TestParseError_BothBodyShapes(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantMsgIn string
	}{
		{"0.13 style", 404, `{"error":"ledger not found"}`, "", "ledger not found"},
		{"0.15 style", 409, `{"error":"dup","error_detail":{"code":"TXN_DUPLICATE_REFERENCE","message":"reference r1 has already been used"}}`, "TXN_DUPLICATE_REFERENCE", "already been used"},
		{"errors key", 400, `{"errors":"bad filter"}`, "", "bad filter"},
		{"errors as object", 400, `{"errors":{"field":"x"}}`, "", "field"},
		{"detail without error", 400, `{"error_detail":{"code":"GEN_VALIDATION_ERROR","message":"missing ledger_id"}}`, "GEN_VALIDATION_ERROR", "missing ledger_id"},
		{"plain text", 502, "Bad Gateway", "", "Bad Gateway"},
		{"empty body", 500, "", "", ""},
		{"html", 500, "<html><body>oops</body></html>", "", "oops"},
	}
	for _, tt := range tests {
		e := parseError(tt.status, []byte(tt.body))
		if e.StatusCode != tt.status || e.Code != tt.wantCode || !strings.Contains(e.Message, tt.wantMsgIn) {
			t.Errorf("%s: %+v", tt.name, e)
		}
	}
}

func TestParseError_TruncatesLongBodies(t *testing.T) {
	long := strings.Repeat("x", 5000)
	if e := parseError(500, []byte(long)); len(e.Message) > 210 {
		t.Errorf("message not truncated: %d chars", len(e.Message))
	}
	if e := parseError(500, []byte(`{"error":"`+long+`"}`)); len(e.Message) > 210 {
		t.Errorf("structured message not truncated: %d chars", len(e.Message))
	}
}

func TestErrorString(t *testing.T) {
	e := &Error{StatusCode: 404, Code: "LGR_NOT_FOUND", Message: "ledger not found"}
	if got := e.Error(); got != "blnk: HTTP 404 LGR_NOT_FOUND: ledger not found" {
		t.Errorf("Error() = %q", got)
	}
	if got := (&Error{StatusCode: 500}).Error(); got != "blnk: HTTP 500" {
		t.Errorf("Error() = %q", got)
	}
}

func TestErrorClassifiers(t *testing.T) {
	mk := func(status int, code, msg string) error {
		return fmt.Errorf("wrapped: %w", &Error{StatusCode: status, Code: code, Message: msg})
	}

	if !IsNotFound(mk(404, "", "")) || IsNotFound(mk(400, "", "")) || IsNotFound(errors.New("x")) || IsNotFound(nil) {
		t.Error("IsNotFound")
	}
	if !IsConflict(mk(409, "", "")) || IsConflict(mk(404, "", "")) {
		t.Error("IsConflict")
	}
	if !IsRateLimited(mk(429, "", "")) || IsRateLimited(mk(500, "", "")) {
		t.Error("IsRateLimited")
	}
	if !IsUnauthorized(mk(401, "", "")) || !IsUnauthorized(mk(403, "", "")) || IsUnauthorized(mk(404, "", "")) {
		t.Error("IsUnauthorized")
	}

	// Duplicate reference: structured code (0.15+) AND the message older servers send.
	if !IsDuplicateReference(mk(409, "TXN_DUPLICATE_REFERENCE", "")) {
		t.Error("duplicate reference by code")
	}
	if !IsDuplicateReference(mk(400, "", "reference r-1 has already been used")) {
		t.Error("duplicate reference by message (0.13 style)")
	}
	if IsDuplicateReference(mk(400, "", "currency already been used")) || IsDuplicateReference(mk(409, "LGR_DUPLICATE", "ledger exists")) {
		t.Error("unrelated duplicates must not match")
	}

	if !IsInsufficientFunds(mk(400, "TXN_INSUFFICIENT_FUNDS", "")) || !IsInsufficientFunds(mk(400, "", "Insufficient funds in source")) || IsInsufficientFunds(mk(400, "", "bad")) {
		t.Error("IsInsufficientFunds")
	}
}

func TestEndToEndErrorsThroughTheClient(t *testing.T) {
	s := newServer(t, rawReply(409, `{"error":"x","error_detail":{"code":"TXN_DUPLICATE_REFERENCE","message":"reference r1 has already been used"}}`))
	c := client(t, s)
	_, err := c.Transactions.Record(ctx(t), validTx())
	if !IsDuplicateReference(err) || !IsConflict(err) {
		t.Errorf("err = %v", err)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "TXN_DUPLICATE_REFERENCE" {
		t.Errorf("errors.As failed: %v", err)
	}
}

func TestErrorsNeverContainTheAPIKey(t *testing.T) {
	s := newServer(t, rawReply(401, `{"error":"invalid key"}`))
	c := client(t, s, func(c *Config) { c.APIKey = "SUPER-SECRET-KEY" })
	_, err := c.Ledgers.List(ctx(t))
	if err == nil || strings.Contains(err.Error(), "SUPER-SECRET-KEY") {
		t.Errorf("err = %v", err)
	}
	// Transport errors too.
	s.srv.Close()
	_, err = c.Ledgers.Create(ctx(t), CreateLedgerRequest{Name: "x"})
	if err == nil || strings.Contains(err.Error(), "SUPER-SECRET-KEY") {
		t.Errorf("transport err = %v", err)
	}
}
