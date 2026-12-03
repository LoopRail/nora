package ports

import (
	"context"
	"math/big"
)

// Deposit is money that arrived on a chain, to be credited to a ledger balance.
type Deposit struct {
	// Reference is the ledger's idempotency key: the same deposit always carries the
	// same one, so sending it twice credits once.
	Reference string
	// BalanceID is the ledger balance to credit.
	BalanceID string
	Currency  string
	// Amount is in the token's base units; Decimals says how many of those digits are
	// fractional (6 for USDC), so the ledger can keep the exact amount.
	Amount      *big.Int
	Decimals    int
	Description string
	Metadata    map[string]any
}

// Ledger records deposits in the books.
type Ledger interface {
	// Deposit credits the balance and returns the ledger's transaction id. It is
	// idempotent on Reference: a repeat returns the original transaction's id and does
	// not credit again. A deposit the ledger rejects is an error.
	Deposit(ctx context.Context, d Deposit) (transactionID string, err error)
}
