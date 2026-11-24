package blnk

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrInvalidRequest is wrapped by errors returned for requests rejected before
// they are sent (missing required fields, bad ids).
var ErrInvalidRequest = errors.New("blnk: invalid request")

// Error is a non-2xx response from the Blnk server.
//
// Blnk 0.15+ returns {"error": "...", "error_detail": {"code": "...", "message": "..."}};
// older servers return only {"error": "..."}. Code is empty in the latter case,
// so prefer the Is* helpers, which look at both the code and the status.
type Error struct {
	StatusCode int
	Code       string // e.g. TXN_DUPLICATE_REFERENCE; empty on servers that don't send one
	Message    string
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "blnk: HTTP %d", e.StatusCode)
	if e.Code != "" {
		b.WriteString(" " + e.Code)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	return b.String()
}

// parseError understands both error body shapes and falls back to a short
// snippet of the body. The body is never stored whole: it can echo personal data.
func parseError(status int, body []byte) *Error {
	e := &Error{StatusCode: status}

	var env struct {
		Error       json.RawMessage `json:"error"`
		Errors      json.RawMessage `json:"errors"`
		ErrorDetail *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error_detail"`
	}
	if json.Unmarshal(body, &env) == nil {
		if env.ErrorDetail != nil {
			e.Code = env.ErrorDetail.Code
			e.Message = env.ErrorDetail.Message
		}
		if e.Message == "" {
			e.Message = rawText(env.Error)
		}
		if e.Message == "" {
			e.Message = rawText(env.Errors)
		}
	}
	if e.Message == "" {
		e.Message = snippet(string(body))
	}
	return e
}

// rawText returns a JSON string's value, or a compact form of other JSON.
func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return snippet(s)
	}
	return snippet(string(raw))
}

func snippet(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

func asError(err error) (*Error, bool) {
	var e *Error
	return e, errors.As(err, &e)
}

// IsNotFound reports whether err is a 404 from Blnk.
func IsNotFound(err error) bool {
	e, ok := asError(err)
	return ok && e.StatusCode == http.StatusNotFound
}

// IsConflict reports whether err is a 409 from Blnk.
func IsConflict(err error) bool {
	e, ok := asError(err)
	return ok && e.StatusCode == http.StatusConflict
}

// IsDuplicateReference reports whether a transaction was rejected because its
// reference was already used, meaning an earlier attempt was recorded. It
// matches the structured code (0.15+) and the message older servers send.
func IsDuplicateReference(err error) bool {
	e, ok := asError(err)
	if !ok {
		return false
	}
	return e.Code == "TXN_DUPLICATE_REFERENCE" ||
		strings.Contains(strings.ToLower(e.Message), "reference") && strings.Contains(strings.ToLower(e.Message), "already been used")
}

// IsRateLimited reports whether err is a 429 from Blnk.
func IsRateLimited(err error) bool {
	e, ok := asError(err)
	return ok && e.StatusCode == http.StatusTooManyRequests
}

// IsUnauthorized reports a missing/invalid/expired key (401) or insufficient permissions (403).
func IsUnauthorized(err error) bool {
	e, ok := asError(err)
	return ok && (e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden)
}

// IsInsufficientFunds reports a rejected transaction due to insufficient balance.
func IsInsufficientFunds(err error) bool {
	e, ok := asError(err)
	if !ok {
		return false
	}
	return e.Code == "TXN_INSUFFICIENT_FUNDS" || strings.Contains(strings.ToLower(e.Message), "insufficient")
}
