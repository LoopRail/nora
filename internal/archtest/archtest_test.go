package archtest

import (
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

// The dependency rule: source code dependencies point inward only.
//
//	cmd (composition root)  ->  everything
//	infrastructure/*        ->  domain, ports, consts, pkg   (never application, cmd, or each other)
//	application             ->  domain, ports, consts, pkg
//	ports                   ->  domain, consts
//	domain                  ->  consts
//	pkg/*                   ->  other pkg only               (reusable: nothing from internal/)
//
// Inside cmd/nora the commands are kept independent too:
//
//	cmd/nora/internal/cli          ->  app, commands/*        (the only place that lists the commands)
//	cmd/nora/internal/commands/X   ->  app                    (never another command, never cli)
//	cmd/nora/internal/app          ->  nothing under cmd/     (commands depend on it, not the reverse)
//
// Adapters are independent of one another; they are only ever combined in cmd.
// Test files are deliberately not checked (an end-to-end test may import across layers).

const module = "github.com/LoopRail/nora"

type layer string

const (
	layerCore           layer = "core" // internal/consts, internal/domain
	layerPorts          layer = "ports"
	layerApplication    layer = "application"
	layerInfrastructure layer = "infrastructure"
	layerPkg            layer = "pkg"
	layerCmd            layer = "cmd"
	layerSkip           layer = "skip"
	layerUnknown        layer = "unknown"
)

// classify assigns a package (path relative to the module) to a layer.
func classify(rel string) layer {
	switch {
	case rel == "internal/consts" || rel == "internal/domain":
		return layerCore
	case rel == "internal/ports":
		return layerPorts
	case rel == "internal/application":
		return layerApplication
	case strings.HasPrefix(rel, "internal/infrastructure/"):
		return layerInfrastructure
	case rel == "internal/archtest":
		return layerSkip
	case rel == "pkg" || strings.HasPrefix(rel, "pkg/"):
		return layerPkg
	case rel == "cmd" || strings.HasPrefix(rel, "cmd/"):
		return layerCmd
	}
	return layerUnknown
}

// thirdPartyAllowed lists the only non-stdlib, non-nora imports the inner
// layers may have. Adding to this list should be a conscious decision.
var thirdPartyAllowed = map[layer]map[string]bool{
	layerCore: {
		// address types: EVM address parsing and base58 for Solana keys
		"github.com/ethereum/go-ethereum/common": true,
		"github.com/btcsuite/btcutil/base58":     true,
	},
	layerPorts:       {},
	layerApplication: {},
}

// bannedStdlibInner are stdlib packages that signal infrastructure concerns
// (network, process, database) leaking into the inner layers.
var bannedStdlibInner = map[string]bool{
	"net/http": true, "net": true, "database/sql": true, "os/exec": true, "os": true,
}

type pkgInfo struct {
	ImportPath string
	Imports    []string
}

func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

func rel(path string) (string, bool) {
	if path == module {
		return "", true
	}
	r, ok := strings.CutPrefix(path, module+"/")
	return r, ok
}

// check returns every rule violation in the graph, sorted.
func check(graph []pkgInfo) []string {
	var v []string
	add := func(format string, a ...any) { v = append(v, fmt.Sprintf(format, a...)) }

	for _, p := range graph {
		from, ok := rel(p.ImportPath)
		if !ok {
			continue
		}
		fl := classify(from)
		if fl == layerSkip {
			continue
		}
		if fl == layerUnknown {
			add("%s: not assigned to a layer; add it to classify() in internal/archtest (and think about where it belongs)", from)
			continue
		}

		for _, imp := range p.Imports {
			// third-party and stdlib
			to, isNora := rel(imp)
			if !isNora {
				switch fl {
				case layerCore, layerPorts, layerApplication:
					switch {
					case isStdlib(imp):
						if bannedStdlibInner[imp] {
							add("%s (%s) imports %s: the %s layer must not do I/O; define a port instead", from, fl, imp, fl)
						}
					case !thirdPartyAllowed[fl][imp]:
						add("%s (%s) imports third-party %s: not allowed in the %s layer (allow-list in archtest if it is a deliberate exception)", from, fl, imp, fl)
					}
				}
				continue
			}

			tl := classify(to)
			if tl == layerSkip || tl == layerUnknown {
				continue
			}
			bad := func(why string) { add("%s (%s) imports %s (%s): %s", from, fl, to, tl, why) }

			switch fl {
			case layerCore:
				if to != "internal/consts" && to != "internal/domain" {
					bad("domain may depend only on consts")
				}
			case layerPorts:
				if tl != layerCore {
					bad("ports may depend only on the domain")
				}
			case layerApplication:
				switch tl {
				case layerInfrastructure:
					bad("the application layer must not know adapters; depend on a port and wire the adapter in cmd")
				case layerCmd:
					bad("nothing may import cmd")
				}
			case layerInfrastructure:
				switch {
				case tl == layerApplication:
					bad("adapters must not depend on use cases")
				case tl == layerCmd:
					bad("nothing may import cmd")
				case tl == layerInfrastructure && to != from:
					bad("adapters must be independent of each other; combine them in cmd")
				}
			case layerPkg:
				if tl != layerPkg {
					bad("pkg is reusable and must not import internal/ or cmd")
				}
			case layerCmd:
				// The composition root may import any internal layer, but its own packages
				// are structured: commands are independent of one another.
				if tl == layerCmd {
					if why := cmdRuleViolation(from, to); why != "" {
						bad(why)
					}
				}
			}
			if tl == layerCmd && fl != layerCmd {
				// already reported per-layer above for most layers; make it universal
				if fl == layerCore || fl == layerPorts || fl == layerPkg {
					bad("nothing may import cmd")
				}
			}
		}
	}

	sort.Strings(v)
	return v
}

const (
	cmdCommandsPrefix = "cmd/nora/internal/commands/"
	cmdApp            = "cmd/nora/internal/app"
	cmdCLI            = "cmd/nora/internal/cli"
)

// commandOf returns the command a package belongs to ("watch" for
// cmd/nora/internal/commands/watch), or "" if it is not a command package.
func commandOf(pkg string) string {
	rest, ok := strings.CutPrefix(pkg, cmdCommandsPrefix)
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	return name
}

// cmdRuleViolation checks one import between two packages under cmd/.
func cmdRuleViolation(from, to string) string {
	switch {
	case from == cmdApp || strings.HasPrefix(from, cmdApp+"/"):
		return "app is shared by the commands and must not depend on them or on cli"
	case commandOf(from) != "":
		if to == cmdCLI || strings.HasPrefix(to, cmdCLI+"/") {
			return "a command must not import cli: cli assembles the commands, not the reverse"
		}
		if other := commandOf(to); other != "" && other != commandOf(from) {
			return "commands must be independent of each other; share code through app"
		}
	}
	return ""
}

// --- the real graph ---------------------------------------------------------------

func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Skipf("cannot locate the module (go toolchain unavailable?): %v", err)
	}
	return strings.TrimSpace(string(out))
}

func realGraph(t *testing.T) []pkgInfo {
	t.Helper()
	cmd := exec.Command("go", "list", "-json=ImportPath,Imports", "./...")
	cmd.Dir = moduleRoot(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var graph []pkgInfo
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var p pkgInfo
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		graph = append(graph, p)
	}
	if len(graph) < 10 {
		t.Fatalf("only %d packages found; the check would be vacuous", len(graph))
	}
	return graph
}

func TestLayeringIsRespected(t *testing.T) {
	if v := check(realGraph(t)); len(v) > 0 {
		t.Errorf("%d layering violation(s):\n  %s", len(v), strings.Join(v, "\n  "))
	}
}

func TestEveryPackageBelongsToALayer(t *testing.T) {
	for _, p := range realGraph(t) {
		if r, ok := rel(p.ImportPath); ok && classify(r) == layerUnknown {
			t.Errorf("%s is not in any layer", r)
		}
	}
}

// --- the rules themselves must be able to fail --------------------------------------

// g builds a graph node. Imports that start with internal/, pkg/ or cmd/ are
// module-relative; everything else (stdlib, third-party) is used as written.
func g(from string, imports ...string) pkgInfo {
	full := make([]string, len(imports))
	for i, imp := range imports {
		switch {
		case strings.HasPrefix(imp, "internal/"), strings.HasPrefix(imp, "pkg/"), strings.HasPrefix(imp, "cmd/"):
			full[i] = module + "/" + imp
		default:
			full[i] = imp
		}
	}
	return pkgInfo{ImportPath: module + "/" + from, Imports: full}
}

func TestRulesDetectViolations(t *testing.T) {
	tests := []struct {
		name  string
		graph []pkgInfo
		want  string // substring of the violation; "" means the graph must be clean
	}{
		{"clean graph", []pkgInfo{
			g("internal/domain", "internal/consts", "github.com/ethereum/go-ethereum/common", "math/big"),
			g("internal/ports", "internal/domain", "context"),
			g("internal/application", "internal/domain", "internal/ports", "pkg/logger"),
			g("internal/infrastructure/redis", "internal/domain", "internal/ports", "pkg/logger", "github.com/redis/go-redis/v9"),
			g("pkg/logger", "log/slog"),
			g("cmd/nora", "internal/application", "internal/infrastructure/redis"),
		}, ""},

		{"application imports an adapter", []pkgInfo{
			g("internal/application", "internal/infrastructure/blockchain"),
		}, "must not know adapters"},
		{"domain imports ports", []pkgInfo{
			g("internal/domain", "internal/ports"),
		}, "domain may depend only on consts"},
		{"domain imports an adapter", []pkgInfo{
			g("internal/domain", "internal/infrastructure/config"),
		}, "domain may depend only on consts"},
		{"ports import application", []pkgInfo{
			g("internal/ports", "internal/application"),
		}, "ports may depend only on the domain"},
		{"adapter imports a use case", []pkgInfo{
			g("internal/infrastructure/http", "internal/application"),
		}, "must not depend on use cases"},
		{"adapters depend on each other", []pkgInfo{
			g("internal/infrastructure/blockchain", "internal/infrastructure/config"),
		}, "independent of each other"},
		{"pkg imports internal", []pkgInfo{
			g("pkg/tokens", "internal/infrastructure/config"),
		}, "must not import internal"},
		{"pkg imports domain", []pkgInfo{
			g("pkg/blnk", "internal/domain"),
		}, "must not import internal"},
		{"something imports cmd", []pkgInfo{
			g("internal/application", "cmd/nora"),
		}, "nothing may import cmd"},
		{"domain imports a database driver", []pkgInfo{
			g("internal/domain", "github.com/redis/go-redis/v9"),
		}, "third-party"},
		{"application imports a chain client", []pkgInfo{
			g("internal/application", "github.com/ethereum/go-ethereum/ethclient"),
		}, "third-party"},
		{"ports import net/http", []pkgInfo{
			g("internal/ports", "net/http"),
		}, "must not do I/O"},
		{"domain reads the OS", []pkgInfo{
			g("internal/domain", "os"),
		}, "must not do I/O"},
		{"a command imports another command", []pkgInfo{
			g("cmd/nora/internal/commands/watch", "cmd/nora/internal/commands/wallet"),
		}, "independent of each other"},
		{"a command imports cli", []pkgInfo{
			g("cmd/nora/internal/commands/indexer", "cmd/nora/internal/cli"),
		}, "must not import cli"},
		{"app imports a command", []pkgInfo{
			g("cmd/nora/internal/app", "cmd/nora/internal/commands/chains"),
		}, "must not depend on them"},
		{"app imports cli", []pkgInfo{
			g("cmd/nora/internal/app", "cmd/nora/internal/cli"),
		}, "must not depend on them"},
		{"a command may import app and any internal layer", []pkgInfo{
			g("cmd/nora/internal/commands/watch", "cmd/nora/internal/app", "internal/domain", "internal/infrastructure/persistence"),
			g("cmd/nora/internal/cli", "cmd/nora/internal/app", "cmd/nora/internal/commands/watch", "cmd/nora/internal/commands/wallet"),
			g("cmd/nora", "cmd/nora/internal/cli"),
		}, ""},
		{"unclassified package", []pkgInfo{
			g("internal/newthing", "internal/domain"),
		}, "not assigned to a layer"},
	}
	for _, tt := range tests {
		got := check(tt.graph)
		switch {
		case tt.want == "" && len(got) != 0:
			t.Errorf("%s: unexpected violations: %v", tt.name, got)
		case tt.want != "" && !strings.Contains(strings.Join(got, "\n"), tt.want):
			t.Errorf("%s: want a violation containing %q, got %v", tt.name, tt.want, got)
		}
	}
}

func TestAnAdapterMayImportItself(t *testing.T) {
	if v := check([]pkgInfo{g("internal/infrastructure/blockchain", "internal/infrastructure/blockchain")}); len(v) != 0 {
		t.Errorf("self import flagged: %v", v)
	}
}

func TestTestOnlyPackageIsSkipped(t *testing.T) {
	if v := check([]pkgInfo{g("internal/archtest", "internal/application", "net/http")}); len(v) != 0 {
		t.Errorf("archtest must not police itself: %v", v)
	}
}
