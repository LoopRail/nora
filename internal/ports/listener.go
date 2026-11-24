package ports

import "context"

// ChainListener listens for token transfers on a specific chain.
// Implementations are network-specific (EVM, SVM, etc.).
type ChainListener interface {
	// Start blocks until ctx is cancelled or a fatal error occurs.
	// On non-fatal errors it should log and retry internally.
	Start(ctx context.Context) error
}

// ConfirmationTracker follows events a ChainListener reported as pending and
// promotes them to confirmed (or drops them if they are reverted or never land).
// Networks whose transactions are final on arrival need none.
type ConfirmationTracker interface {
	// Start blocks until ctx is cancelled.
	Start(ctx context.Context) error
}
