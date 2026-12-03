package domain

import "errors"

// Errors returned by the wallet and transfer repositories. Callers match them with
// errors.Is; the wrapped message says which record was meant.
var (
	// ErrInvalid wraps every validation failure of a value the caller supplied.
	ErrInvalid = errors.New("invalid")

	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")

	// ErrMasterRetired: the master wallet can no longer be used for new work.
	ErrMasterRetired = errors.New("master wallet is retired")

	// ErrNoIndexAvailable: the master has run out of derivation indexes (or is retired).
	ErrNoIndexAvailable = errors.New("no derivation index available")

	// ErrUnknownWallet: a transfer involves an address that is not one of ours.
	ErrUnknownWallet = errors.New("address is not a known wallet")

	// ErrChainNotActive: the address is ours, but its master wallet is not active on the
	// chain the transfer was seen on. This means something is watching a chain nobody
	// enabled, which is a configuration problem to surface, not to swallow.
	ErrChainNotActive = errors.New("wallet's master is not active on this chain")

	// ErrTransferMismatch: the same chain position was reported with different facts
	// (another amount, recipient or token). The chain cannot do that, so something is
	// wrong upstream.
	ErrTransferMismatch = errors.New("transfer contradicts the recorded one")

	// ErrTransferFinal: a confirmed transfer cannot be dropped or moved.
	ErrTransferFinal = errors.New("transfer is confirmed and final")

	// ErrTransferDropped: a dropped transfer must be seen again (recorded as pending)
	// before it can be confirmed.
	ErrTransferDropped = errors.New("transfer was dropped and must be seen again")
)

// Sentinels lists every error above. The API layer keeps a mapping for each, and a test
// fails if one is added here without being mapped there.
func Sentinels() []error {
	return []error{
		ErrInvalid, ErrNotFound, ErrAlreadyExists, ErrMasterRetired, ErrNoIndexAvailable,
		ErrUnknownWallet, ErrChainNotActive, ErrTransferMismatch, ErrTransferFinal, ErrTransferDropped,
	}
}
