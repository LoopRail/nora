package blockchain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gagliardetto/solana-go/rpc/jsonrpc"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// verifyTimeout bounds each network call a verifier makes.
const verifyTimeout = 15 * time.Second

// NewVerifier returns the live-network verifier for a chain's network type.
func NewVerifier(chain domain.Chain) (ports.ChainVerifier, error) {
	switch chain.NetworkType {
	case domain.EVM:
		return &evmVerifier{chain: chain}, nil
	case domain.SVM:
		return &svmVerifier{chain: chain}, nil
	case domain.Stellar:
		return &stellarVerifier{chain: chain}, nil
	default:
		return nil, fmt.Errorf("unsupported network type: %s", chain.NetworkType)
	}
}

// report accumulates checks.
type report struct {
	chain  domain.Chain
	checks []ports.Check
}

func (r *report) add(status ports.CheckStatus, name, format string, a ...any) {
	r.checks = append(r.checks, ports.Check{Name: name, Status: status, Detail: fmt.Sprintf(format, a...)})
}

func (r *report) ok(name, format string, a ...any)   { r.add(ports.CheckOK, name, format, a...) }
func (r *report) warn(name, format string, a ...any) { r.add(ports.CheckWarn, name, format, a...) }

func (r *report) fail(name, format string, a ...any) { r.add(ports.CheckFail, name, format, a...) }

// failErr records a failure, scrubbing endpoint URLs from the error: HTTP
// clients put the full request URL in their errors, and RPC URLs carry API keys.
func (r *report) failErr(name, what string, err error) {
	r.fail(name, "%s: %s", what, scrub(errText(err), r.chain))
}

// errText turns an error into one readable line. Solana's JSON-RPC errors print
// as a multi-line Go struct dump by default.
func errText(err error) string {
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return fmt.Sprintf("RPC error %d: %s", rpcErr.Code, rpcErr.Message)
	}
	return strings.Join(strings.Fields(err.Error()), " ")
}

func (r *report) failed() bool {
	for _, c := range r.checks {
		if c.Status == ports.CheckFail {
			return true
		}
	}
	return false
}

// scrub replaces the chain's RPC URLs in text with their redacted form.
func scrub(text string, chain domain.Chain) string {
	for _, u := range []string{chain.RPC.HTTP, chain.RPC.WSS} {
		if u != "" {
			text = strings.ReplaceAll(text, u, domain.RedactURL(u))
		}
	}
	return text
}

func tokenName(t domain.Token) string { return "token " + t.Symbol }

func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, verifyTimeout)
}
