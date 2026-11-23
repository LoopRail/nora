// Package vault is a small, repo-agnostic HashiCorp Vault client.
//
// It depends on nothing outside this module's third-party imports, so any
// service can use it: embed [Config] in your own config struct, call [New], and
// accept a [Reader] wherever you need secrets (tests can pass a [Memory]).
//
// Supported: KV v1 and v2 engines, token and AppRole authentication (with an
// automatic re-login when an AppRole token expires), namespaces, a custom CA
// and request timeouts. Secret values never appear in errors or in the
// output of [Config.String].
package vault

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
)

var (
	// ErrNotFound means the secret path does not exist (or is not readable).
	ErrNotFound = errors.New("vault: secret not found")
	// ErrKeyNotFound means the secret exists but lacks the requested field.
	ErrKeyNotFound = errors.New("vault: key not found in secret")
)

// Reader is the read-only view of a secret store. Depend on this interface,
// not on [Client], so callers can be tested with [Memory] and other backends
// can be swapped in.
type Reader interface {
	// GetSecret returns every field of the secret at path (relative to the mount).
	GetSecret(ctx context.Context, path string) (map[string]any, error)
	// GetSecretValue returns one field of the secret at path as a string.
	GetSecretValue(ctx context.Context, path, key string) (string, error)
}

// AppRoleConfig authenticates with Vault's AppRole method.
type AppRoleConfig struct {
	RoleID    string `yaml:"role_id,omitempty"`
	SecretID  string `yaml:"secret_id,omitempty"`
	MountPath string `yaml:"mount_path,omitempty"` // auth mount, default "approle"
}

// Config describes how to reach a Vault. All fields are optional in YAML; embed
// it in your own config (the tags make it work inline or nested).
//
// Authentication: set Token, or AppRole, or neither to fall back to the
// standard VAULT_TOKEN environment variable. Address falls back to VAULT_ADDR.
type Config struct {
	Enabled        bool          `yaml:"enabled,omitempty"`
	Address        string        `yaml:"address,omitempty"`
	Token          string        `yaml:"token,omitempty"`
	AppRole        AppRoleConfig `yaml:"approle,omitempty"`
	MountPath      string        `yaml:"mount_path,omitempty"`      // secrets engine mount, default "secret"
	KVVersion      int           `yaml:"kv_version,omitempty"`      // 1 or 2, default 2
	Namespace      string        `yaml:"namespace,omitempty"`       // Vault Enterprise / HCP namespace
	CACert         string        `yaml:"ca_cert,omitempty"`         // path to a PEM CA bundle
	TimeoutSeconds int           `yaml:"timeout_seconds,omitempty"` // per-request timeout, default 10
}

const (
	defaultMount   = "secret"
	defaultTimeout = 10 * time.Second
)

// Validate reports configuration mistakes without contacting Vault.
func (c Config) Validate() error {
	if c.Address == "" {
		return errors.New("vault address is required")
	}
	if !strings.HasPrefix(c.Address, "http://") && !strings.HasPrefix(c.Address, "https://") {
		return errors.New("vault address must be a full URL (http:// or https://)")
	}
	if c.KVVersion != 0 && c.KVVersion != 1 && c.KVVersion != 2 {
		return fmt.Errorf("vault kv_version must be 1 or 2, got %d", c.KVVersion)
	}
	if c.TimeoutSeconds < 0 {
		return errors.New("vault timeout_seconds must not be negative")
	}
	if (c.AppRole.RoleID == "") != (c.AppRole.SecretID == "") {
		return errors.New("vault approle needs both role_id and secret_id")
	}
	if c.AppRole.RoleID != "" && c.Token != "" {
		return errors.New("vault: set either token or approle, not both")
	}
	return nil
}

// String redacts credentials so a Config can be logged safely.
func (c Config) String() string {
	auth := "env"
	switch {
	case c.Token != "":
		auth = "token(***)"
	case c.AppRole.RoleID != "":
		auth = "approle(***)"
	}
	return fmt.Sprintf("vault{address=%s mount=%s kv=v%d namespace=%q auth=%s}",
		c.Address, c.mount(), c.kv(), c.Namespace, auth)
}

// GoString makes %#v redact as well.
func (c Config) GoString() string { return c.String() }

func (c Config) mount() string {
	if m := strings.Trim(c.MountPath, "/"); m != "" {
		return m
	}
	return defaultMount
}

func (c Config) kv() int {
	if c.KVVersion == 1 {
		return 1
	}
	return 2
}

func (c Config) timeout() time.Duration {
	if c.TimeoutSeconds > 0 {
		return time.Duration(c.TimeoutSeconds) * time.Second
	}
	return defaultTimeout
}

// Client reads secrets from a Vault server. It implements [Reader] and is safe
// for concurrent use.
type Client struct {
	cfg   Config
	vault *vaultapi.Client

	mu sync.Mutex // serialises AppRole re-login
}

var _ Reader = (*Client)(nil)

// New builds a client and, for AppRole, logs in immediately so credential
// problems surface at startup rather than on first use.
func New(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.Address == "" {
		return nil, errors.New("vault address is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	apiCfg := vaultapi.DefaultConfig()
	if apiCfg.Error != nil {
		return nil, fmt.Errorf("vault config: %w", apiCfg.Error)
	}
	apiCfg.Address = cfg.Address
	apiCfg.Timeout = cfg.timeout()
	if cfg.CACert != "" {
		if err := apiCfg.ConfigureTLS(&vaultapi.TLSConfig{CACert: cfg.CACert}); err != nil {
			return nil, fmt.Errorf("vault tls: %w", err)
		}
	}

	api, err := vaultapi.NewClient(apiCfg)
	if err != nil {
		return nil, fmt.Errorf("vault client: %w", err)
	}
	if cfg.Namespace != "" {
		api.SetNamespace(cfg.Namespace)
	}
	if cfg.Token != "" {
		api.SetToken(cfg.Token)
	}

	c := &Client{cfg: cfg, vault: api}
	if cfg.AppRole.RoleID != "" {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *Client) login(ctx context.Context) error {
	mount := strings.Trim(c.cfg.AppRole.MountPath, "/")
	if mount == "" {
		mount = "approle"
	}
	secret, err := c.vault.Logical().WriteWithContext(ctx, "auth/"+mount+"/login", map[string]any{
		"role_id":   c.cfg.AppRole.RoleID,
		"secret_id": c.cfg.AppRole.SecretID,
	})
	if err != nil {
		return fmt.Errorf("vault approle login: %w", err)
	}
	if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
		return errors.New("vault approle login returned no token")
	}
	c.vault.SetToken(secret.Auth.ClientToken)
	return nil
}

// readPath is the API path of a secret for the configured engine version.
func (c *Client) readPath(path string) string {
	path = strings.Trim(path, "/")
	if c.cfg.kv() == 1 {
		return c.cfg.mount() + "/" + path
	}
	return c.cfg.mount() + "/data/" + path
}

func (c *Client) read(ctx context.Context, path string) (*vaultapi.Secret, error) {
	return c.vault.Logical().ReadWithContext(ctx, c.readPath(path))
}

// GetSecret implements [Reader].
func (c *Client) GetSecret(ctx context.Context, path string) (map[string]any, error) {
	secret, err := c.read(ctx, path)
	if isForbidden(err) && c.cfg.AppRole.RoleID != "" {
		// An AppRole token may have expired: log in again once and retry.
		c.mu.Lock()
		loginErr := c.login(ctx)
		c.mu.Unlock()
		if loginErr != nil {
			return nil, loginErr
		}
		secret, err = c.read(ctx, path)
	}
	if err != nil {
		return nil, fmt.Errorf("vault read %s: %w", path, err)
	}
	if secret == nil || secret.Data == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}

	if c.cfg.kv() == 1 {
		return secret.Data, nil
	}
	data, ok := secret.Data["data"].(map[string]any)
	if !ok {
		// KV v2 returns data=null for a deleted version.
		return nil, fmt.Errorf("%w: %s (deleted or malformed)", ErrNotFound, path)
	}
	return data, nil
}

// GetSecretValue implements [Reader].
func (c *Client) GetSecretValue(ctx context.Context, path, key string) (string, error) {
	data, err := c.GetSecret(ctx, path)
	if err != nil {
		return "", err
	}
	return Value(data, path, key)
}

func isForbidden(err error) bool {
	var re *vaultapi.ResponseError
	return errors.As(err, &re) && re.StatusCode == http.StatusForbidden
}

// Value extracts one field of a secret as a string without ever echoing the
// value in an error. Implementations of [Reader] can use it to behave exactly
// like [Client]: a missing or null field is [ErrKeyNotFound], numbers and
// booleans are formatted, and nested objects are rejected.
func Value(data map[string]any, path, key string) (string, error) {
	v, ok := data[key]
	if !ok {
		return "", fmt.Errorf("%w: %q in %s", ErrKeyNotFound, key, path)
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case nil:
		return "", fmt.Errorf("%w: %q in %s is null", ErrKeyNotFound, key, path)
	case map[string]any, []any:
		return "", fmt.Errorf("vault key %q in %s is not a scalar", key, path)
	default:
		return fmt.Sprintf("%v", t), nil
	}
}
