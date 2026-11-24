package infisical

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// protectedEnv are never overwritten, matching the Infisical CLI: replacing
// these would break the user's shell, not configure the application.
var protectedEnv = map[string]bool{
	"HOME": true, "PATH": true, "PS1": true, "PS2": true, "PWD": true, "EDITOR": true,
	"XAUTHORITY": true, "USER": true, "TERM": true, "TERMINFO": true, "SHELL": true, "MAIL": true,
}

func isProtected(name string) bool {
	return protectedEnv[name] || strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "LC_")
}

// Result says what ApplyEnv did. It holds variable NAMES only, never values,
// so it is safe to log.
type Result struct {
	Applied      []string // set (or replaced, when overriding)
	KeptExisting []string // already set in the environment and left alone
	Protected    []string // shell-critical names that are never touched
	Invalid      []string // not valid environment variable names
}

// ApplyEnv exports vars into the process environment. Existing variables win
// unless override is true; protected and invalid names are skipped.
func ApplyEnv(vars map[string]string, override bool) Result {
	return applyEnv(vars, override, os.LookupEnv, os.Setenv)
}

func applyEnv(vars map[string]string, override bool, lookup func(string) (string, bool), set func(string, string) error) Result {
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)

	var r Result
	for _, name := range names {
		switch {
		case !envName.MatchString(name):
			r.Invalid = append(r.Invalid, name)
		case isProtected(name):
			r.Protected = append(r.Protected, name)
		default:
			if _, exists := lookup(name); exists && !override {
				r.KeptExisting = append(r.KeptExisting, name)
				continue
			}
			if err := set(name, vars[name]); err != nil {
				r.Invalid = append(r.Invalid, name)
				continue
			}
			r.Applied = append(r.Applied, name)
		}
	}
	return r
}

// LoadEnv fetches the configured folders and exports them as environment
// variables, honouring Config.OverrideEnv.
func (c *Client) LoadEnv(ctx context.Context) (Result, error) {
	vars, err := c.Env(ctx)
	if err != nil {
		return Result{}, err
	}
	return ApplyEnv(vars, c.cfg.OverrideEnv), nil
}

// credentialEnv are the bootstrap credentials. They are only needed to log in.
var credentialEnv = []string{EnvToken, EnvAccessToken, EnvClientSecret}

// ScrubCredentials removes the bootstrap credentials from the process
// environment once they have been used, so they are not inherited by child
// processes or visible to anything that dumps the environment.
func ScrubCredentials() {
	for _, k := range credentialEnv {
		_ = os.Unsetenv(k)
	}
}

// Summary is a one-line, value-free description of a Result for logs.
func (r Result) Summary() string {
	return fmt.Sprintf("applied=%d kept_existing=%d protected=%d invalid=%d",
		len(r.Applied), len(r.KeptExisting), len(r.Protected), len(r.Invalid))
}
