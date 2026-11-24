// Package infisical reads secrets from Infisical (https://infisical.com) and can
// export them as environment variables.
//
// It implements [vault.Reader], so code written against that interface works
// with Infisical as well as HashiCorp Vault. A folder maps to a "secret" and the
// secret names inside it map to its "fields":
//
//	r.GetSecretValue(ctx, "/nora", "LEDGER_API_KEY")
//
// For configuration, [Client.LoadEnv] fetches every secret in the configured
// folders and sets them as environment variables, the same job `infisical run`
// does, so a config that reads ${VAR} picks them up. Because that must happen
// before the config file is read, the settings come from the environment (see
// [ConfigFromEnv]) rather than from the config file.
package infisical

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config describes how to reach Infisical and which secrets to load. The yaml
// tags let another repo embed it in its own config.
//
// Authenticate with either Token (a machine-identity access token) or Universal
// Auth (ClientID + ClientSecret), which is exchanged for a token at startup and
// renewed automatically.
type Config struct {
	Enabled bool `yaml:"enabled,omitempty"`
	// Domain is the Infisical instance, default https://app.infisical.com
	// (https://eu.infisical.com for the EU cloud, or your self-hosted URL).
	Domain      string   `yaml:"domain,omitempty"`
	ProjectID   string   `yaml:"project_id,omitempty"`
	Environment string   `yaml:"environment,omitempty"`  // environment slug, default "dev"
	SecretPaths []string `yaml:"secret_paths,omitempty"` // folders to load; later ones win; default ["/"]

	Token            string `yaml:"token,omitempty"`
	ClientID         string `yaml:"client_id,omitempty"`
	ClientSecret     string `yaml:"client_secret,omitempty"`
	OrganizationSlug string `yaml:"organization_slug,omitempty"`

	// OverrideEnv makes Infisical values replace environment variables that are
	// already set. By default the existing environment wins.
	OverrideEnv    bool `yaml:"override_env,omitempty"`
	TimeoutSeconds int  `yaml:"timeout_seconds,omitempty"` // per-request timeout, default 15
}

const (
	// DefaultDomain is Infisical's US cloud.
	DefaultDomain      = "https://app.infisical.com"
	defaultEnvironment = "dev"
	defaultTimeout     = 15 * time.Second
)

func (c Config) domain() string {
	if c.Domain == "" {
		return DefaultDomain
	}
	return strings.TrimRight(c.Domain, "/")
}

func (c Config) environment() string {
	if c.Environment == "" {
		return defaultEnvironment
	}
	return c.Environment
}

func (c Config) timeout() time.Duration {
	if c.TimeoutSeconds > 0 {
		return time.Duration(c.TimeoutSeconds) * time.Second
	}
	return defaultTimeout
}

func (c Config) usesUniversalAuth() bool { return c.ClientID != "" || c.ClientSecret != "" }

// paths returns the normalised folders to read, defaulting to the root.
func (c Config) paths() []string {
	if len(c.SecretPaths) == 0 {
		return []string{"/"}
	}
	out := make([]string, len(c.SecretPaths))
	for i, p := range c.SecretPaths {
		out[i] = normalizePath(p)
	}
	return out
}

func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// Validate reports configuration mistakes without contacting Infisical.
func (c Config) Validate() error {
	if u, err := url.Parse(c.domain()); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("infisical domain must be a full URL (http:// or https://)")
	}
	if strings.TrimSpace(c.ProjectID) == "" {
		return errors.New("infisical project_id is required")
	}
	switch {
	case c.Token != "" && c.usesUniversalAuth():
		return errors.New("infisical: set either token or client_id/client_secret, not both")
	case c.Token == "" && !c.usesUniversalAuth():
		return errors.New("infisical needs credentials: a token, or client_id and client_secret")
	case c.Token == "" && (c.ClientID == "" || c.ClientSecret == ""):
		return errors.New("infisical universal auth needs both client_id and client_secret")
	}
	if c.TimeoutSeconds < 0 {
		return errors.New("infisical timeout_seconds must not be negative")
	}
	for _, p := range c.SecretPaths {
		if strings.Contains(p, "..") {
			return fmt.Errorf("infisical secret path %q must not contain '..'", p)
		}
	}
	return nil
}

// String redacts credentials so a Config can be logged safely.
func (c Config) String() string {
	auth := "none"
	switch {
	case c.Token != "":
		auth = "token(***)"
	case c.usesUniversalAuth():
		auth = "universal-auth(***)"
	}
	return fmt.Sprintf("infisical{domain=%s project=%s env=%s paths=%v auth=%s}",
		c.domain(), c.ProjectID, c.environment(), c.paths(), auth)
}

// GoString makes %#v redact as well.
func (c Config) GoString() string { return c.String() }

// Names of the environment variables [ConfigFromEnv] reads. Most match the
// Infisical CLI, so an existing setup keeps working.
const (
	EnvEnabled      = "INFISICAL_ENABLED" // nora's own switch; the CLI has no equivalent
	EnvDomain       = "INFISICAL_DOMAIN"
	EnvProjectID    = "INFISICAL_PROJECT_ID"
	EnvEnvironment  = "INFISICAL_ENVIRONMENT"
	EnvSecretPath   = "INFISICAL_SECRET_PATH" // comma-separated for several folders
	EnvToken        = "INFISICAL_TOKEN"
	EnvAccessToken  = "INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN" // wins over INFISICAL_TOKEN, like the CLI
	EnvClientID     = "INFISICAL_UNIVERSAL_AUTH_CLIENT_ID"
	EnvClientSecret = "INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET"
	EnvOrgSlug      = "INFISICAL_ORGANIZATION_SLUG"
	EnvOverride     = "INFISICAL_OVERRIDE_ENV"
	EnvTimeout      = "INFISICAL_TIMEOUT_SECONDS"
)

// ConfigFromEnv builds a Config from environment variables. lookup is usually
// os.LookupEnv; tests pass a map-backed function.
func ConfigFromEnv(lookup func(string) (string, bool)) Config {
	get := func(k string) string {
		v, _ := lookup(k)
		return strings.TrimSpace(v)
	}
	flag := func(k string) bool {
		b, _ := strconv.ParseBool(get(k))
		return b
	}

	c := Config{
		Enabled:          flag(EnvEnabled),
		Domain:           get(EnvDomain),
		ProjectID:        get(EnvProjectID),
		Environment:      get(EnvEnvironment),
		Token:            get(EnvAccessToken),
		ClientID:         get(EnvClientID),
		ClientSecret:     get(EnvClientSecret),
		OrganizationSlug: get(EnvOrgSlug),
		OverrideEnv:      flag(EnvOverride),
	}
	if c.Token == "" {
		c.Token = get(EnvToken)
	}
	if raw := get(EnvSecretPath); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.SecretPaths = append(c.SecretPaths, p)
			}
		}
	}
	if n, err := strconv.Atoi(get(EnvTimeout)); err == nil {
		c.TimeoutSeconds = n
	}
	return c
}
