// Package ledger adapts the Blnk client to the ports.Ledger the application uses.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/blnk"
)

// DefaultSource is Blnk's built-in indicator for money coming from outside the books.
const DefaultSource = "@world"

// Blnk records deposits as transactions from an outside source to the user's balance.
type Blnk struct {
	tx     *blnk.TransactionService
	source string
}

var _ ports.Ledger = (*Blnk)(nil)

// NewBlnk builds the adapter. source is the balance (or @indicator) deposits come from;
// empty means DefaultSource.
func NewBlnk(c *blnk.Client, source string) *Blnk {
	if source == "" {
		source = DefaultSource
	}
	return &Blnk{tx: c.Transactions, source: source}
}

func (b *Blnk) Deposit(ctx context.Context, d ports.Deposit) (string, error) {
	if d.Amount == nil || d.Amount.Sign() <= 0 {
		return "", errors.New("deposit amount must be positive")
	}
	if d.Decimals < 0 || d.Decimals > 30 {
		return "", fmt.Errorf("deposit decimals %d out of range", d.Decimals)
	}
	precision := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(d.Decimals)), nil)
	if !precision.IsInt64() {
		return "", fmt.Errorf("deposit decimals %d out of range", d.Decimals)
	}
	desc := d.Description
	if desc == "" {
		desc = "deposit"
	}

	txn, err := b.tx.Record(ctx, blnk.RecordTransactionRequest{
		PreciseAmount: d.Amount,
		Precision:     precision.Int64(),
		Reference:     d.Reference,
		Currency:      d.Currency,
		Description:   desc,
		Source:        b.source,
		Destination:   d.BalanceID,
		// Applied now rather than queued, so a returned id means the money is in the
		// balance and not merely accepted.
		SkipQueue:      true,
		AllowOverdraft: true, // the source is outside the books and has no balance to run out of
		MetaData:       d.Metadata,
	})
	if blnk.IsDuplicateReference(err) {
		// An earlier attempt was recorded (perhaps its reply was lost): use that one.
		txn, err = b.tx.GetByReference(ctx, d.Reference)
	}
	if err != nil {
		return "", err
	}
	if txn.Status == blnk.StatusRejected || txn.Status == blnk.StatusVoid {
		return "", fmt.Errorf("the ledger did not apply the deposit: transaction %s is %s", txn.TransactionID, txn.Status)
	}
	if txn.TransactionID == "" {
		return "", errors.New("the ledger returned no transaction id")
	}
	return txn.TransactionID, nil
}
