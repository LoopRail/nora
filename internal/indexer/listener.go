package indexer

import "context"

// ChainListener listens for token transfers on a specific chain.
// Implementations are network-specific (EVM, SVM, etc.).
type ChainListener interface {
	// Start blocks until ctx is cancelled or a fatal error occurs.
	// On non-fatal errors it should log and retry internally.
	Start(ctx context.Context) error
}
