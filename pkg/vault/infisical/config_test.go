package infisical

import (
	"strings"
	"testing"
)

func TestConfigValidate(t *testing.T) {
	base := Config{ProjectID: "p", Token: "t"}
	mod := func(f func(*Config)) Config { c := base; f(&c); return c }
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"token", base, ""},
		{"universal auth", Config{ProjectID: "p", ClientID: "i", ClientSecret: "s"}, ""},
		{"eu cloud", mod(func(c *Config) { c.Domain = "https://eu.infisical.com" }), ""},
		{"self hosted http", mod(func(c *Config) { c.Domain = "http://infisical.internal:8080" }), ""},
		{"no project", mod(func(c *Config) { c.ProjectID = " " }), "project_id"},
		{"bad domain", mod(func(c *Config) { c.Domain = "infisical.example.com" }), "full URL"},
		{"ftp domain", mod(func(c *Config) { c.Domain = "ftp://x" }), "full URL"},
		{"no credentials", Config{ProjectID: "p"}, "needs credentials"},
		{"token and ua", mod(func(c *Config) { c.ClientID, c.ClientSecret = "i", "s" }), "not both"},
		{"half ua (id)", Config{ProjectID: "p", ClientID: "i"}, "both client_id and client_secret"},
		{"half ua (secret)", Config{ProjectID: "p", ClientSecret: "s"}, "both client_id and client_secret"},
		{"negative timeout", mod(func(c *Config) { c.TimeoutSeconds = -1 }), "timeout"},
		{"path traversal", mod(func(c *Config) { c.SecretPaths = []string{"/a/../b"} }), ".."},
	}
	for _, tt := range tests {
		err := tt.cfg.Validate()
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{"": "/", "/": "/", "nora": "/nora", "/nora/": "/nora", " /a/b/ ": "/a/b", "a/b": "/a/b"} {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigStringRedactsCredentials(t *testing.T) {
	for _, cfg := range []Config{
		{ProjectID: "p", Token: "st.SUPERSECRETTOKEN"},
		{ProjectID: "p", ClientID: "cid", ClientSecret: "SUPERSECRETCLIENT"},
	} {
		for _, out := range []string{cfg.String(), cfg.GoString()} {
			if strings.Contains(out, "SUPERSECRET") {
				t.Errorf("credentials leaked: %s", out)
			}
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	c := ConfigFromEnv(mapLookup(map[string]string{
		EnvEnabled:      "true",
		EnvDomain:       " https://eu.infisical.com ",
		EnvProjectID:    "proj",
		EnvEnvironment:  "staging",
		EnvSecretPath:   "/base, /nora ,,",
		EnvClientID:     "cid",
		EnvClientSecret: "csecret",
		EnvOrgSlug:      "acme",
		EnvOverride:     "1",
		EnvTimeout:      "9",
	}))
	if !c.Enabled || c.Domain != "https://eu.infisical.com" || c.ProjectID != "proj" || c.Environment != "staging" ||
		c.ClientID != "cid" || c.ClientSecret != "csecret" || c.OrganizationSlug != "acme" || !c.OverrideEnv || c.TimeoutSeconds != 9 {
		t.Errorf("config = %#v", c)
	}
	if len(c.SecretPaths) != 2 || c.SecretPaths[0] != "/base" || c.SecretPaths[1] != "/nora" {
		t.Errorf("paths = %v", c.SecretPaths)
	}
}

func TestConfigFromEnv_TokenPrecedenceAndDefaults(t *testing.T) {
	c := ConfigFromEnv(mapLookup(map[string]string{EnvToken: "plain", EnvAccessToken: "access"}))
	if c.Token != "access" {
		t.Errorf("INFISICAL_UNIVERSAL_AUTH_ACCESS_TOKEN must win like in the CLI, got %q", c.Token)
	}
	c = ConfigFromEnv(mapLookup(map[string]string{EnvToken: "plain"}))
	if c.Token != "plain" || c.Enabled || c.OverrideEnv {
		t.Errorf("config = %#v", c)
	}
	empty := ConfigFromEnv(mapLookup(nil))
	if empty.Enabled || empty.Token != "" || len(empty.SecretPaths) != 0 {
		t.Errorf("empty env = %#v", empty)
	}
	// junk numbers and booleans fall back to the defaults instead of failing
	junk := ConfigFromEnv(mapLookup(map[string]string{EnvEnabled: "maybe", EnvTimeout: "soon"}))
	if junk.Enabled || junk.TimeoutSeconds != 0 {
		t.Errorf("junk = %#v", junk)
	}
}
