package ports

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

// RecordResult says what Record did.
type RecordResult struct {
	Transfer domain.Transfer
	// Created is true the first time a transfer is seen.
	Created bool
	// Changed is true when an already-known transfer was updated (re-mined after a
	// re-org, or promoted to confirmed). False means the call changed nothing.
	Changed bool
}

// CreditFunc records one confirmed transfer in the ledger and returns the ledger's
// transaction id. It must use t.LedgerReference as the ledger's idempotency key, so
// that being called twice for the same transfer cannot credit twice.
type CreditFunc func(ctx context.Context, t domain.Transfer) (ledgerTransactionID string, err error)

// TransferRepository stores every transfer the indexer sees, and is the durable queue
// for crediting the ledger.
type TransferRepository interface {
	// Record stores a transfer the indexer saw. It is idempotent: the live feed, gap
	// fill and restarts can all report the same transfer any number of times. The
	// first report creates it; later ones change nothing, except to promote it to
	// confirmed, or to bring a dropped one back after a re-org.
	//
	// symbol is the token's symbol. The wallet is the event's recipient (incoming) or
	// sender (outgoing). Errors: domain.ErrUnknownWallet, domain.ErrChainNotActive,
	// domain.ErrTransferMismatch.
	Record(ctx context.Context, ev domain.TransferEvent, symbol string) (RecordResult, error)

	// Confirm marks a transfer final. Idempotent. domain.ErrNotFound if it was never
	// recorded; domain.ErrTransferDropped if it was dropped and not seen again.
	Confirm(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error)
	// Drop marks a pending transfer as not on the chain any more. Idempotent.
	// domain.ErrTransferFinal if it is already confirmed.
	Drop(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error)

	GetTransfer(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error)
	// ListTransfers returns a wallet's transfers, newest first.
	ListTransfers(ctx context.Context, walletID string, limit int) ([]domain.Transfer, error)

	// CreditConfirmed hands confirmed, uncredited incoming transfers to credit, oldest
	// first, up to limit, and records the ledger id of each that succeeds. Only
	// transfers whose wallet has a ledger balance for the currency are handed over; the
	// others wait until one is set, without holding up the rest. Several workers may
	// call it at once; each transfer goes to one of them. It stops at the first failure,
	// which leaves that transfer uncredited to be retried, and returns how many were
	// credited.
	CreditConfirmed(ctx context.Context, limit int, credit CreditFunc) (int, error)
}
