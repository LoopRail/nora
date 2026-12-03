package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// RetryPolicy is how long TransferRecorder waits between attempts while the database is
// unavailable. The wait doubles from Initial up to Max.
type RetryPolicy struct {
	Initial time.Duration
	Max     time.Duration
}

// DefaultRetry waits 1s, 2s, 4s ... up to 30s.
var DefaultRetry = RetryPolicy{Initial: time.Second, Max: 30 * time.Second}

// TransferRecorder stores the transfers the indexer reports.
//
// An event must never be lost because the database is briefly down, so a failure that may
// pass (a connection error) is retried with backoff until it works or ctx ends. Failures
// that retrying cannot fix are returned for the caller to log and alert on, and the event
// is skipped: an address that is not ours is expected (the registry also holds addresses
// added by hand) and is not reported at all.
type TransferRecorder struct {
	transfers ports.TransferRepository
	chains    map[string]domain.Chain
	retry     RetryPolicy
	// sleep waits for d or until ctx ends; replaced in tests.
	sleep func(ctx context.Context, d time.Duration) error
}

func NewTransferRecorder(transfers ports.TransferRepository, chains map[string]domain.Chain, retry RetryPolicy) *TransferRecorder {
	return &TransferRecorder{transfers: transfers, chains: chains, retry: retry, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Handle records one event. It returns nil when the event was stored, was already stored,
// or is not for one of our wallets. It returns an error for an event that cannot be stored
// however often it is retried (the caller should alert), and for ctx ending while the
// database was unavailable (the event was not stored).
func (r *TransferRecorder) Handle(ctx context.Context, ev domain.TransferEvent) error {
	symbol, err := r.symbol(ev)
	if err != nil {
		return err
	}

	wait := r.retry.Initial
	for attempt := 1; ; attempt++ {
		res, err := r.transfers.Record(ctx, ev, symbol)
		switch {
		case err == nil:
			if res.Created {
				logger.Info("transfer recorded", "chain_id", ev.ChainID, "tx_hash", ev.TxHash, "log_index", ev.LogIndex, "status", res.Transfer.Status, "wallet", res.Transfer.WalletID)
			} else if res.Changed {
				logger.Info("transfer updated", "chain_id", ev.ChainID, "tx_hash", ev.TxHash, "log_index", ev.LogIndex, "status", res.Transfer.Status)
			}
			return nil
		case errors.Is(err, domain.ErrUnknownWallet):
			logger.Debug("transfer is not for one of our wallets", "chain_id", ev.ChainID, "tx_hash", ev.TxHash)
			return nil
		case permanent(err):
			return fmt.Errorf("transfer %s on chain %d can never be recorded: %w", ev.TxHash, ev.ChainID, err)
		}

		logger.Warn("could not record a transfer; will retry", "chain_id", ev.ChainID, "tx_hash", ev.TxHash, "attempt", attempt, "retry_in", wait, "error", err)
		if serr := r.sleep(ctx, wait); serr != nil {
			return fmt.Errorf("transfer %s on chain %d was not recorded before shutdown: %w", ev.TxHash, ev.ChainID, err)
		}
		if wait *= 2; wait > r.retry.Max {
			wait = r.retry.Max
		}
	}
}

// permanent reports whether retrying err cannot help.
func permanent(err error) bool {
	for _, target := range []error{domain.ErrChainNotActive, domain.ErrTransferMismatch, domain.ErrInvalid} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// symbol finds the configured token an event is about. The event names the contract
// that emitted it, which for most chains is the token and for some (Arc) is a system
// emitter. EVM addresses compare without regard to case; others are case-sensitive.
func (r *TransferRecorder) symbol(ev domain.TransferEvent) (string, error) {
	chain, name, ok := domain.ChainByID(r.chains, ev.ChainID)
	if !ok {
		return "", fmt.Errorf("%w: chain %d is not configured", domain.ErrInvalid, ev.ChainID)
	}
	same := func(a, b string) bool {
		if chain.NetworkType == domain.EVM {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	for _, t := range chain.Tokens {
		if same(t.Address, string(ev.Token)) || same(t.EmitterAddress(), string(ev.Token)) {
			return t.Symbol, nil
		}
	}
	return "", fmt.Errorf("%w: token %s is not configured on %s", domain.ErrInvalid, ev.Token, name)
}
