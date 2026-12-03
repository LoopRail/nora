package ports

import "context"

// CheckStatus is the outcome of one verification step.
type CheckStatus string

const (
	CheckOK   CheckStatus = "ok"
	CheckWarn CheckStatus = "warn" // works, but worth a look
	CheckFail CheckStatus = "fail" // the chain cannot be indexed as configured
)

// Check is one thing verified about a chain, e.g. "chain id" or "token USDC decimals".
type Check struct {
	Name   string
	Status CheckStatus
	Detail string // never contains secrets such as RPC URLs with API keys
}

// ChainVerifier checks a chain's configuration against the live network.
type ChainVerifier interface {
	// Verify runs every check and always returns, reporting failures as Check
	// results rather than errors, so one broken endpoint doesn't hide the rest.
	Verify(ctx context.Context) []Check
}
