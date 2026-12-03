// Package chains is the `nora chains` command: verifying configured chains against their live networks.
package chains

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/ports"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
)

// New returns the `nora chains` command.
func New(a *app.App) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "chains",
		Short:       "Inspect the configured chains",
		Annotations: map[string]string{app.SkipRedisAnnotation: "true"},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "check [chain...]",
		Short: "Verify the configured chains against their live networks",
		Long: `Connects to every configured chain (or just the named ones) and checks that it can
really be indexed: the RPC answers, it is the network the config says (EVM chain id,
Stellar passphrase), each token exists there with the configured number of decimals
(Solana: and belongs to the classic token program), and the WebSocket endpoint works.

Prints one line per check and exits non-zero if any fail. Warnings (no WebSocket, a
quiet network) do not fail the run. Needs no Redis. RPC URLs are never printed.`,
		RunE: func(cmd *cobra.Command, names []string) error { return runCheck(a, cmd, names) },
	})
	return cmd
}

type chainResult struct {
	name   string
	chain  domain.Chain
	checks []ports.Check
	err    error
}

func runCheck(a *app.App, cmd *cobra.Command, names []string) error {
	cmd.SilenceUsage = true
	out := cmd.OutOrStdout()

	chains := a.Config.Chains()
	selected, err := selectChains(chains, names)
	if err != nil {
		return err
	}

	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()

	// Independent networks: check them concurrently, print in a stable order.
	results := make([]chainResult, len(selected))
	var wg sync.WaitGroup
	for i, name := range selected {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := chains[name]
			res := chainResult{name: name, chain: c}
			if v, err := blockchain.NewVerifier(c); err != nil {
				res.err = err
			} else {
				res.checks = v.Verify(ctx)
			}
			results[i] = res
		}()
	}
	wg.Wait()

	var fails, warns int
	for _, res := range results {
		fmt.Fprintf(out, "\n%s (%s, chain %d)\n", res.name, res.chain.NetworkType, res.chain.ChainID)
		if res.err != nil {
			fmt.Fprintf(out, "  FAIL  %v\n", res.err)
			fails++
			continue
		}
		for _, c := range res.checks {
			label := map[ports.CheckStatus]string{ports.CheckOK: "ok  ", ports.CheckWarn: "WARN", ports.CheckFail: "FAIL"}[c.Status]
			fmt.Fprintf(out, "  %s  %-22s %s\n", label, c.Name, c.Detail)
			switch c.Status {
			case ports.CheckFail:
				fails++
			case ports.CheckWarn:
				warns++
			}
		}
	}

	fmt.Fprintf(out, "\n%d chain(s) checked: %d failure(s), %d warning(s)\n", len(selected), fails, warns)
	if fails > 0 {
		return fmt.Errorf("%d check(s) failed", fails)
	}
	return nil
}

// selectChains returns the chain names to check, sorted; all of them when none are named.
func selectChains(chains map[string]domain.Chain, names []string) ([]string, error) {
	if len(names) == 0 {
		for n := range chains {
			names = append(names, n)
		}
		sort.Strings(names)
		return names, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if _, ok := chains[n]; !ok {
			known := make([]string, 0, len(chains))
			for k := range chains {
				known = append(known, k)
			}
			sort.Strings(known)
			return nil, fmt.Errorf("unknown chain %q (configured: %v)", n, known)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}
