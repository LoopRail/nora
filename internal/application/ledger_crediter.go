package application

import (
	"context"
	"fmt"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// crediterBatch is how many transfers one pass hands to the ledger.
const crediterBatch = 50

// LedgerCrediter credits confirmed deposits to the ledger.
//
// It is safe to run in several processes at once (each transfer goes to one worker), and
// safe to crash at any point: the ledger call carries the transfer's stable reference, so
// a deposit sent twice is credited once, and a transfer is marked credited only after the
// ledger accepted it. A deposit whose wallet has no ledger balance yet is left alone until
// one is set; it does not hold up the others.
type LedgerCrediter struct {
	transfers ports.TransferRepository
	wallets   ports.WalletRepository
	ledger    ports.Ledger
	chains    map[string]domain.Chain
	// OnError, if set, is called with every failure to credit, for alerting. The failure
	// is also logged.
	OnError func(error)
}

func NewLedgerCrediter(transfers ports.TransferRepository, wallets ports.WalletRepository, ledger ports.Ledger, chains map[string]domain.Chain) *LedgerCrediter {
	return &LedgerCrediter{transfers: transfers, wallets: wallets, ledger: ledger, chains: chains}
}

// CreditPending credits what is waiting, one batch at a time, until nothing is left or
// one fails. It returns how many were credited.
func (c *LedgerCrediter) CreditPending(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := c.transfers.CreditConfirmed(ctx, crediterBatch, c.credit)
		total += n
		if err != nil {
			return total, err
		}
		if n < crediterBatch {
			return total, nil
		}
	}
}

// Run credits on every tick until ctx ends. A failure is reported and retried on the next
// tick: a stuck deposit is never dropped, and the ones behind it wait for it.
func (c *LedgerCrediter) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		n, err := c.CreditPending(ctx)
		if n > 0 {
			logger.Info("credited deposits to the ledger", "count", n)
		}
		if err != nil && ctx.Err() == nil {
			logger.Error("could not credit a deposit; will retry", "error", err)
			if c.OnError != nil {
				c.OnError(err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *LedgerCrediter) credit(ctx context.Context, t domain.Transfer) (string, error) {
	decimals, err := c.decimals(t)
	if err != nil {
		return "", err
	}
	balance, err := c.wallets.LedgerBalance(ctx, t.WalletID, t.Symbol)
	if err != nil {
		return "", err
	}
	return c.ledger.Deposit(ctx, ports.Deposit{
		Reference:   t.LedgerReference,
		BalanceID:   balance,
		Currency:    t.Symbol,
		Amount:      t.Amount,
		Decimals:    decimals,
		Description: fmt.Sprintf("%s deposit", t.Symbol),
		Metadata: map[string]any{
			"chain_id": t.ChainID, "tx_hash": t.TxHash, "log_index": t.LogIndex,
			"from": t.From, "to": t.To, "wallet_id": t.WalletID, "memo": t.Memo,
		},
	})
}

// decimals is the precision of the transfer's amount: the configured token's decimals.
func (c *LedgerCrediter) decimals(t domain.Transfer) (int, error) {
	chain, name, ok := domain.ChainByID(c.chains, t.ChainID)
	if !ok {
		return 0, fmt.Errorf("%w: chain %d is not configured", domain.ErrInvalid, t.ChainID)
	}
	for _, tok := range chain.Tokens {
		if tok.Symbol == t.Symbol {
			return tok.Decimals, nil
		}
	}
	return 0, fmt.Errorf("%w: token %s is not configured on %s", domain.ErrInvalid, t.Symbol, name)
}
