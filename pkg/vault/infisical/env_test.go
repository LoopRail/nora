package infisical

import (
	"os"
	"strings"
	"testing"
)

func fakeEnv(initial map[string]string) (func(string) (string, bool), func(string, string) error, map[string]string) {
	env := map[string]string{}
	for k, v := range initial {
		env[k] = v
	}
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		func(k, v string) error { env[k] = v; return nil }, env
}

func TestApplyEnv_ExistingVariablesWinByDefault(t *testing.T) {
	lookup, set, env := fakeEnv(map[string]string{"KEEP": "shell-value"})
	res := applyEnv(map[string]string{"KEEP": "infisical", "NEW": "n"}, false, lookup, set)

	if env["KEEP"] != "shell-value" || env["NEW"] != "n" {
		t.Errorf("env = %v", env)
	}
	if strings.Join(res.Applied, ",") != "NEW" || strings.Join(res.KeptExisting, ",") != "KEEP" {
		t.Errorf("result = %+v", res)
	}
}

func TestApplyEnv_OverrideReplacesExisting(t *testing.T) {
	lookup, set, env := fakeEnv(map[string]string{"X": "old"})
	res := applyEnv(map[string]string{"X": "new"}, true, lookup, set)
	if env["X"] != "new" || len(res.Applied) != 1 || len(res.KeptExisting) != 0 {
		t.Errorf("env=%v result=%+v", env, res)
	}
}

func TestApplyEnv_ProtectedAndInvalidNamesAreSkipped(t *testing.T) {
	lookup, set, env := fakeEnv(map[string]string{"PATH": "/usr/bin"})
	res := applyEnv(map[string]string{
		"PATH": "/evil", "HOME": "/evil", "LC_ALL": "x", "XDG_CONFIG_HOME": "x", "SHELL": "/evil", "USER": "evil",
		"bad-name": "x", "1STARTS_WITH_DIGIT": "x", "HAS SPACE": "x", "": "x", "A=B": "x",
		"GOOD_ONE": "ok", "_underscore": "ok", "lower": "ok",
	}, true, lookup, set) // override=true: protection must hold even then

	if env["PATH"] != "/usr/bin" {
		t.Errorf("PATH was overwritten: %q", env["PATH"])
	}
	for _, name := range []string{"HOME", "LC_ALL", "XDG_CONFIG_HOME", "SHELL", "USER", "bad-name", "1STARTS_WITH_DIGIT", "HAS SPACE", "A=B"} {
		if _, set := env[name]; set {
			t.Errorf("%q must not be exported", name)
		}
	}
	if len(res.Applied) != 3 || len(res.Protected) != 6 || len(res.Invalid) != 5 {
		t.Errorf("result = %s", res.Summary())
	}
	if env["GOOD_ONE"] != "ok" || env["_underscore"] != "ok" || env["lower"] != "ok" {
		t.Errorf("valid names were not applied: %v", env)
	}
}

func TestApplyEnv_ValuesWithSpecialCharactersAreKeptVerbatim(t *testing.T) {
	lookup, set, env := fakeEnv(nil)
	weird := "line1\nline2 = \"quoted\" $VAR `cmd` =trailing=  "
	applyEnv(map[string]string{"PRIVATE_PEM": weird}, false, lookup, set)
	if env["PRIVATE_PEM"] != weird {
		t.Errorf("value was altered: %q", env["PRIVATE_PEM"])
	}
}

func TestResultsNeverContainValues(t *testing.T) {
	lookup, set, _ := fakeEnv(map[string]string{"B": "existing"})
	res := applyEnv(map[string]string{"A": "SECRET-VALUE-1", "B": "SECRET-VALUE-2", "PATH": "SECRET-VALUE-3", "bad-name": "SECRET-VALUE-4"}, false, lookup, set)
	for _, s := range [][]string{res.Applied, res.KeptExisting, res.Protected, res.Invalid, {res.Summary()}} {
		if strings.Contains(strings.Join(s, ","), "SECRET-VALUE") {
			t.Errorf("a result leaks a value: %v", s)
		}
	}
}

func TestApplyEnv_IsDeterministic(t *testing.T) {
	vars := map[string]string{"C": "1", "A": "1", "B": "1", "E": "1", "D": "1"}
	for i := 0; i < 20; i++ {
		lookup, set, _ := fakeEnv(nil)
		if got := strings.Join(applyEnv(vars, false, lookup, set).Applied, ""); got != "ABCDE" {
			t.Fatalf("order = %s", got)
		}
	}
}

func TestLoadEnv_EndToEndIntoTheRealEnvironment(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/": folder(sec("INFISICAL_TEST_FROM_SERVER", "v1"), sec("INFISICAL_TEST_EXISTING", "from-server"))})
	t.Setenv("INFISICAL_TEST_EXISTING", "from-shell")
	os.Unsetenv("INFISICAL_TEST_FROM_SERVER")
	t.Cleanup(func() { os.Unsetenv("INFISICAL_TEST_FROM_SERVER") })

	c, _ := New(ctx(t), tokenCfg(f))
	res, err := c.LoadEnv(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("INFISICAL_TEST_FROM_SERVER") != "v1" || os.Getenv("INFISICAL_TEST_EXISTING") != "from-shell" {
		t.Errorf("env not applied as expected: result %s", res.Summary())
	}

	cfg := tokenCfg(f)
	cfg.OverrideEnv = true
	c, _ = New(ctx(t), cfg)
	if _, err := c.LoadEnv(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("INFISICAL_TEST_EXISTING") != "from-server" {
		t.Error("override_env must replace the existing variable")
	}
}

func TestLoadEnv_FailureLeavesTheEnvironmentUntouched(t *testing.T) {
	f := newFake(t, map[string]map[string]any{"/ok": folder(sec("INFISICAL_TEST_PARTIAL", "x"))})
	os.Unsetenv("INFISICAL_TEST_PARTIAL")
	cfg := tokenCfg(f)
	cfg.SecretPaths = []string{"/ok", "/missing"}
	c, _ := New(ctx(t), cfg)

	if _, err := c.LoadEnv(ctx(t)); err == nil {
		t.Fatal("expected an error")
	}
	if _, set := os.LookupEnv("INFISICAL_TEST_PARTIAL"); set {
		t.Error("a failed load must not leave a half-applied environment")
	}
}

func TestScrubCredentials(t *testing.T) {
	for _, k := range credentialEnv {
		t.Setenv(k, "secret")
	}
	t.Setenv(EnvClientID, "keep-id")
	ScrubCredentials()
	for _, k := range credentialEnv {
		if _, set := os.LookupEnv(k); set {
			t.Errorf("%s still set", k)
		}
	}
	if os.Getenv(EnvClientID) != "keep-id" {
		t.Error("the client id is not a secret and must stay")
	}
}
