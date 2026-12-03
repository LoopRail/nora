package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/logger"
)

// Every API error response has the same shape, so a client can handle errors in one place:
//
//	{"error": {"code": "not_found", "message": "wallet 7f3a... ", "request_id": "..."}}
//
// code is stable and meant for programs; message is meant for people. request_id is
// echoed from the X-Request-Id header when the caller sent one.

// ErrorBody is the JSON shape of an error response.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

// Classification is how an error is reported to the client and to the operator.
type Classification struct {
	Status  int
	Code    string
	Message string
	// Alarm means the error is not the caller's fault and someone should look: it is
	// logged as an error. Ordinary client mistakes (bad input, not found) are not.
	Alarm bool
}

// rule maps one domain error to a response.
type rule struct {
	target error
	status int
	code   string
	alarm  bool
}

// rules are tried in order; the first sentinel found anywhere in the error chain wins.
var rules = []rule{
	{domain.ErrInvalid, nethttp.StatusBadRequest, "invalid_request", false},
	{domain.ErrNotFound, nethttp.StatusNotFound, "not_found", false},
	{domain.ErrUnknownWallet, nethttp.StatusNotFound, "unknown_wallet", false},
	{domain.ErrAlreadyExists, nethttp.StatusConflict, "already_exists", false},
	{domain.ErrMasterRetired, nethttp.StatusConflict, "master_retired", false},
	{domain.ErrNoIndexAvailable, nethttp.StatusConflict, "no_index_available", true},
	{domain.ErrTransferFinal, nethttp.StatusConflict, "transfer_final", false},
	{domain.ErrTransferDropped, nethttp.StatusConflict, "transfer_dropped", false},

	// These two are not the caller's doing: the data or the configuration is wrong.
	{domain.ErrTransferMismatch, nethttp.StatusConflict, "transfer_mismatch", true},
	{domain.ErrChainNotActive, nethttp.StatusInternalServerError, "chain_not_active", true},
}

// statusClientClosedRequest is nginx's non-standard code for a client that hung up.
const statusClientClosedRequest = 499

// Classify decides what a client is told about err. Only errors this service defines
// have their text shown: anything else (a database failure, a vault error, a bug) gets a
// generic message, because its text can name hosts, tables or secrets.
func Classify(err error) Classification {
	switch {
	case err == nil:
		return Classification{nethttp.StatusInternalServerError, "internal", "internal error", true}
	case errors.Is(err, context.Canceled):
		return Classification{statusClientClosedRequest, "request_cancelled", "the request was cancelled", false}
	case errors.Is(err, context.DeadlineExceeded):
		return Classification{nethttp.StatusGatewayTimeout, "timeout", "the request took too long", false}
	}
	for _, r := range rules {
		if errors.Is(err, r.target) {
			return Classification{r.status, r.code, detail(err, r.target), r.alarm}
		}
	}
	return Classification{nethttp.StatusInternalServerError, "internal", "internal error", true}
}

// detail is the part of the message after the sentinel's own text, which says which
// record was meant ("master wallet 7f3a..."). When there is none, the sentinel's text is used.
func detail(err, sentinel error) string {
	prefix := sentinel.Error() + ": "
	msg := err.Error()
	if i := strings.Index(msg, prefix); i >= 0 {
		if rest := msg[i+len(prefix):]; rest != "" {
			return rest
		}
	}
	return sentinel.Error()
}

// WriteError writes err as the standard JSON error response, and logs it as an error
// when it is an alarm (see Classification.Alarm), keeping the full text out of the response.
func WriteError(w nethttp.ResponseWriter, r *nethttp.Request, err error) {
	c := Classify(err)
	if c.Alarm {
		logger.Error("api request failed", "method", r.Method, "path", r.URL.Path, "code", c.Code, "error", err)
	}
	body := ErrorBody{Error: ErrorDetail{Code: c.Code, Message: c.Message, RequestID: r.Header.Get("X-Request-Id")}}
	writeJSON(w, c.Status, body)
}

func writeJSON(w nethttp.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Invalid builds an error that is reported as 400 invalid_request with the given text.
// Use it for problems with what the client sent: a malformed body, a bad query parameter.
func Invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalid, fmt.Sprintf(format, args...))
}

// NotFoundHandler answers unknown routes with the standard error body (instead of the
// plain text net/http would send).
func NotFoundHandler() nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		WriteError(w, r, fmt.Errorf("%w: no route for %s %s", domain.ErrNotFound, r.Method, r.URL.Path))
	})
}

// MethodNotAllowedHandler answers a known route used with the wrong method. allow is the
// list of methods the route accepts, sent in the Allow header as HTTP requires.
func MethodNotAllowedHandler(allow ...string) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeJSON(w, nethttp.StatusMethodNotAllowed, ErrorBody{Error: ErrorDetail{
			Code:      "method_not_allowed",
			Message:   fmt.Sprintf("%s is not allowed here; use %s", r.Method, strings.Join(allow, ", ")),
			RequestID: r.Header.Get("X-Request-Id"),
		}})
	})
}

// Recover turns a panic in a handler into the standard 500 response and logs it, so one
// bad request cannot take the server down or leak a stack trace to the client.
func Recover(next nethttp.Handler) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == nethttp.ErrAbortHandler { // the sanctioned way to abort a response
					panic(rec)
				}
				WriteError(w, r, fmt.Errorf("panic in handler: %v", rec))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
