// Package blnk is a small Go client for the Blnk ledger (https://blnkfinance.com).
//
// It depends on nothing outside this module's third-party imports, so any
// service can use it: embed [Config] in your own config, call [New], and use
// the per-resource services on the returned [Client].
//
// Money: amounts are integers. Send and read `precise_amount` (minor units)
// together with `precision` (the multiplier, e.g. 1_000_000 for a 6-decimal
// token) and use [math/big.Int]; floating point is deliberately not exposed
// for amounts. See [PrecisionForDecimals].
//
// Retries: only GET requests are retried (network errors, 429, 502-504).
// Writes are never retried automatically because a timed-out POST may have
// been applied. Transactions carry a unique `reference`; to recover from an
// unknown outcome, look it up with Transactions.GetByReference or re-send and
// treat [IsDuplicateReference] as "already recorded".
package blnk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config describes how to reach a Blnk server. Embed it in your own config.
type Config struct {
	Enabled        bool   `yaml:"enabled,omitempty"`
	Host           string `yaml:"host,omitempty"`            // e.g. http://localhost:5001
	APIKey         string `yaml:"api_key,omitempty"`         // Blnk secret/API key; empty when the server is not in secure mode
	TimeoutSeconds int    `yaml:"timeout_seconds,omitempty"` // per-request timeout, default 30
}

const (
	defaultTimeout = 30 * time.Second
	maxBodyBytes   = 16 << 20
	maxGetRetries  = 3
	apiKeyHeader   = "X-Blnk-Key"
)

// Validate reports configuration mistakes without contacting the server.
func (c Config) Validate() error {
	if c.Host == "" {
		return errors.New("blnk host is required")
	}
	if !strings.HasPrefix(c.Host, "http://") && !strings.HasPrefix(c.Host, "https://") {
		return errors.New("blnk host must be a full URL (http:// or https://)")
	}
	if c.TimeoutSeconds < 0 {
		return errors.New("blnk timeout_seconds must not be negative")
	}
	return nil
}

// String redacts the API key so a Config can be logged safely.
func (c Config) String() string {
	key := "none"
	if c.APIKey != "" {
		key = "***"
	}
	return fmt.Sprintf("blnk{host=%s api_key=%s timeout=%s}", c.Host, key, c.timeout())
}

// GoString makes %#v redact as well.
func (c Config) GoString() string { return c.String() }

func (c Config) timeout() time.Duration {
	if c.TimeoutSeconds > 0 {
		return time.Duration(c.TimeoutSeconds) * time.Second
	}
	return defaultTimeout
}

// retryBackoff is the base delay between GET retries (a variable so tests can shrink it).
var retryBackoff = 200 * time.Millisecond

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient replaces the underlying http.Client (for custom TLS, proxies or tracing).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// Client talks to a Blnk server. It is safe for concurrent use.
type Client struct {
	cfg       Config
	base      string
	http      *http.Client
	userAgent string

	Ledgers         *LedgerService
	Balances        *BalanceService
	Identities      *IdentityService
	Transactions    *TransactionService
	BalanceMonitors *BalanceMonitorService
}

// New validates cfg and builds a client. It does not contact the server; use
// [Client.Health] to check connectivity.
func New(cfg Config, opts ...Option) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c := &Client{
		cfg:       cfg,
		base:      strings.TrimRight(cfg.Host, "/"),
		http:      &http.Client{Timeout: cfg.timeout()},
		userAgent: "blnk-go",
	}
	for _, o := range opts {
		o(c)
	}
	c.Ledgers = &LedgerService{c}
	c.Balances = &BalanceService{c}
	c.Identities = &IdentityService{c}
	c.Transactions = &TransactionService{c}
	c.BalanceMonitors = &BalanceMonitorService{c}
	return c, nil
}

// do performs one API call. in is JSON-encoded as the body (nil for none) and
// out receives the decoded JSON response (nil to discard it).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("blnk: encode request: %w", err)
		}
	}
	full := c.base + path
	if len(query) > 0 {
		full += "?" + query.Encode()
	}

	retries := 0
	if method == http.MethodGet {
		retries = maxGetRetries
	}

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, full, reader)
		if err != nil {
			return fmt.Errorf("blnk: build request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.cfg.APIKey != "" {
			req.Header.Set(apiKeyHeader, c.cfg.APIKey)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if attempt < retries && ctx.Err() == nil {
				if sleepErr := sleep(ctx, backoff(attempt)); sleepErr != nil {
					return sleepErr
				}
				continue
			}
			return fmt.Errorf("blnk: %s %s: %w", method, path, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("blnk: read response: %w", readErr)
		}

		if resp.StatusCode/100 == 2 {
			if out == nil || len(bytes.TrimSpace(data)) == 0 {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("blnk: decode %s %s response: %w", method, path, err)
			}
			return nil
		}

		if attempt < retries && retryableStatus(resp.StatusCode) {
			if sleepErr := sleep(ctx, backoff(attempt)); sleepErr != nil {
				return sleepErr
			}
			continue
		}
		return parseError(resp.StatusCode, data)
	}
}

func retryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func backoff(attempt int) time.Duration { return retryBackoff * time.Duration(1<<uint(attempt)) }

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// pathID validates and escapes an identifier used in a URL path. An empty id
// would otherwise silently turn "GET /ledgers/{id}" into "GET /ledgers" (list).
func pathID(kind, id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("%w: %s id is required", ErrInvalidRequest, kind)
	}
	return url.PathEscape(id), nil
}
