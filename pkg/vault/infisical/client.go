package infisical

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/LoopRail/nora/pkg/vault"
)

const (
	maxBodyBytes = 16 << 20
	maxRetries   = 3
)

// Variables so tests can shrink them.
var (
	retryBackoff     = 300 * time.Millisecond
	maxRateLimitWait = 30 * time.Second
)

// Client reads secrets from Infisical. It implements [vault.Reader] and is safe
// for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
	base string

	mu    sync.Mutex
	token string
}

var _ vault.Reader = (*Client)(nil)

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient replaces the underlying http.Client (custom TLS, proxy, tracing).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// New validates cfg and, for Universal Auth, logs in immediately so bad
// credentials surface at startup. With a Token it makes no request.
func New(ctx context.Context, cfg Config, opts ...Option) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c := &Client{
		cfg:   cfg,
		base:  cfg.domain(),
		http:  &http.Client{Timeout: cfg.timeout()},
		token: cfg.Token,
	}
	for _, o := range opts {
		o(c)
	}
	if cfg.usesUniversalAuth() {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// login exchanges the Universal Auth client credentials for an access token.
func (c *Client) login(ctx context.Context) error {
	body := map[string]string{"clientId": c.cfg.ClientID, "clientSecret": c.cfg.ClientSecret}
	if c.cfg.OrganizationSlug != "" {
		body["organizationSlug"] = c.cfg.OrganizationSlug
	}
	var out struct {
		AccessToken string `json:"accessToken"`
	}
	if err := c.send(ctx, http.MethodPost, "/api/v1/auth/universal-auth/login", nil, body, "", &out); err != nil {
		return fmt.Errorf("infisical universal auth login failed: %w", err)
	}
	if out.AccessToken == "" {
		return errors.New("infisical universal auth login returned no access token")
	}
	c.mu.Lock()
	c.token = out.AccessToken
	c.mu.Unlock()
	return nil
}

func (c *Client) currentToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// get performs an authenticated GET, renewing a Universal Auth token once on 401.
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	err := c.send(ctx, http.MethodGet, path, q, nil, c.currentToken(), out)
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized && c.cfg.usesUniversalAuth() {
		if loginErr := c.login(ctx); loginErr != nil {
			return loginErr
		}
		return c.send(ctx, http.MethodGet, path, q, nil, c.currentToken(), out)
	}
	return err
}

// send performs one call. GETs and the (idempotent) login are retried on
// network errors, 429 and 502-504; Infisical states the 429 wait in its message.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, in any, token string, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return fmt.Errorf("infisical: encode request: %w", err)
		}
	}
	full := c.base + path
	if len(q) > 0 {
		full += "?" + q.Encode()
	}

	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, full, body)
		if err != nil {
			return fmt.Errorf("infisical: build request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "nora-infisical")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if attempt < maxRetries && ctx.Err() == nil {
				if sleepErr := sleep(ctx, backoff(attempt)); sleepErr != nil {
					return sleepErr
				}
				continue
			}
			return fmt.Errorf("infisical: %s %s: %w", method, path, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("infisical: read response: %w", readErr)
		}

		if resp.StatusCode/100 == 2 {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("infisical: decode %s response: %w", path, err)
			}
			return nil
		}

		apiErr := parseError(resp.StatusCode, data)
		if attempt < maxRetries && retryable(resp.StatusCode) {
			wait := backoff(attempt)
			if resp.StatusCode == http.StatusTooManyRequests {
				if w := rateLimitWait(apiErr.Message); w > 0 {
					wait = min(w, maxRateLimitWait)
				}
			}
			if sleepErr := sleep(ctx, wait); sleepErr != nil {
				return sleepErr
			}
			continue
		}
		return apiErr
	}
}

func retryable(code int) bool {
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

type listResponse struct {
	Secrets []secret `json:"secrets"`
	Imports []struct {
		SecretPath  string   `json:"secretPath"`
		Environment string   `json:"environment"`
		Secrets     []secret `json:"secrets"`
	} `json:"imports"`
}

type secret struct {
	SecretKey         string `json:"secretKey"`
	SecretValue       string `json:"secretValue"`
	SecretValueHidden bool   `json:"secretValueHidden"`
	Type              string `json:"type"`
}

// list fetches the secrets of one folder (references expanded, imports
// included). Imports are merged first so the folder's own secrets win, and a
// later import beats an earlier one, as Infisical documents.
func (c *Client) list(ctx context.Context, path string) (map[string]string, error) {
	q := url.Values{
		"projectId":              {c.cfg.ProjectID},
		"environment":            {c.cfg.environment()},
		"secretPath":             {normalizePath(path)},
		"viewSecretValue":        {"true"},
		"expandSecretReferences": {"true"},
		"includeImports":         {"true"},
	}
	var resp listResponse
	if err := c.get(ctx, "/api/v4/secrets", q, &resp); err != nil {
		return nil, err
	}

	out := make(map[string]string)
	add := func(list []secret) error {
		for _, s := range list {
			if s.SecretKey == "" {
				continue
			}
			// A hidden value means this identity may see the name but not the
			// value. Exporting an empty string would be a silent misconfiguration.
			if s.SecretValueHidden {
				return fmt.Errorf("infisical: the value of %q in %s is hidden from this identity (grant it read-value access)", s.SecretKey, normalizePath(path))
			}
			out[s.SecretKey] = s.SecretValue
		}
		return nil
	}
	for _, imp := range resp.Imports {
		if err := add(imp.Secrets); err != nil {
			return nil, err
		}
	}
	if err := add(resp.Secrets); err != nil {
		return nil, err
	}
	return out, nil
}

// GetSecret implements [vault.Reader]: every secret in the folder, by name.
func (c *Client) GetSecret(ctx context.Context, path string) (map[string]any, error) {
	m, err := c.list(ctx, path)
	if err != nil {
		var apiErr *Error
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", vault.ErrNotFound, normalizePath(path))
		}
		return nil, err
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out, nil
}

// GetSecretValue implements [vault.Reader]: one secret in the folder.
func (c *Client) GetSecretValue(ctx context.Context, path, key string) (string, error) {
	data, err := c.GetSecret(ctx, path)
	if err != nil {
		return "", err
	}
	return vault.Value(data, normalizePath(path), key)
}

// Env returns the secrets of all configured folders merged into one map; a
// later folder overrides an earlier one (like repeating --path in the CLI).
func (c *Client) Env(ctx context.Context) (map[string]string, error) {
	merged := make(map[string]string)
	for _, p := range c.cfg.paths() {
		m, err := c.list(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("infisical folder %s: %w", p, err)
		}
		for k, v := range m {
			merged[k] = v
		}
	}
	return merged, nil
}
