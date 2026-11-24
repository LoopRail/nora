package infisical

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LoopRail/nora/pkg/vault"
)

// Error is a non-2xx response from Infisical. It never carries secret values.
type Error struct {
	StatusCode int
	Code       string // Infisical's "error" field, e.g. NotFound, UnauthorizedError
	Message    string
	RequestID  string // quote this to Infisical support
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "infisical: HTTP %d", e.StatusCode)
	if e.Code != "" {
		b.WriteString(" " + e.Code)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.RequestID != "" {
		b.WriteString(" (request " + e.RequestID + ")")
	}
	return b.String()
}

// Is lets errors.Is(err, vault.ErrNotFound) work for a missing folder, so
// callers can treat Infisical and HashiCorp Vault alike. Infisical also answers
// 404 when the identity merely lacks access, which is deliberate on their side.
func (e *Error) Is(target error) bool {
	return target == vault.ErrNotFound && e.StatusCode == 404
}

// parseError understands {"reqId","statusCode","message","error"}, where
// message may be a string or a list of strings.
func parseError(status int, body []byte) *Error {
	e := &Error{StatusCode: status}
	var env struct {
		ReqID   string          `json:"reqId"`
		Message json.RawMessage `json:"message"`
		Error   string          `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil {
		e.RequestID = env.ReqID
		e.Code = env.Error
		e.Message = messageText(env.Message)
	}
	if e.Message == "" {
		e.Message = snippet(string(body))
	}
	return e
}

func messageText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return snippet(s)
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return snippet(strings.Join(list, "; "))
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

var retryAfter = regexp.MustCompile(`(?i)try again in (\d+) seconds?`)

// rateLimitWait extracts the wait Infisical reports in a 429 message (it sends
// no Retry-After header), or 0 if absent.
func rateLimitWait(message string) time.Duration {
	m := retryAfter.FindStringSubmatch(message)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}
