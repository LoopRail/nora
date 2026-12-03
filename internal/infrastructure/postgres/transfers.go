package postgres

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// TransferStore is the Postgres implementation of ports.TransferRepository.
type TransferStore struct{ pool *pgxpool.Pool }

var _ ports.TransferRepository = (*TransferStore)(nil)

func NewTransferStore(pool *pgxpool.Pool) *TransferStore { return &TransferStore{pool: pool} }

const transferCols = `id, chain_id, tx_hash, log_index, master_id, wallet_id, direction, token, symbol,
    from_address, to_address, amount::text, block_number, block_hash, memo, status,
    ledger_reference, ledger_transaction_id, credited_at, detected_at, confirmed_at, dropped_at`

func scanTransfer(row pgx.Row) (domain.Transfer, error) {
	var t domain.Transfer
	var direction, status, amount string
	var logIndex int32
	var block int64
	var ledgerID *string
	err := row.Scan(&t.ID, &t.ChainID, &t.TxHash, &logIndex, &t.MasterID, &t.WalletID, &direction, &t.Token, &t.Symbol,
		&t.From, &t.To, &amount, &block, &t.BlockHash, &t.Memo, &status,
		&t.LedgerReference, &ledgerID, &t.CreditedAt, &t.DetectedAt, &t.ConfirmedAt, &t.DroppedAt)
	if err != nil {
		return t, err
	}
	t.LogIndex, t.BlockNumber = uint(logIndex), uint64(block)
	t.Direction, t.Status = domain.Direction(direction), domain.TransferStatus(status)
	t.LedgerTransactionID = derefString(ledgerID)
	var ok bool
	if t.Amount, ok = new(big.Int).SetString(amount, 10); !ok {
		return t, fmt.Errorf("transfer %s has an unreadable amount %q", t.ID, amount)
	}
	return t, nil
}

func validateEvent(ev domain.TransferEvent, symbol string) error {
	switch {
	case strings.TrimSpace(ev.TxHash) == "":
		return fmt.Errorf("%w: transfer needs a transaction hash", domain.ErrInvalid)
	case ev.ChainID <= 0:
		return fmt.Errorf("%w: transfer needs a chain id", domain.ErrInvalid)
	case ev.Amount == nil || ev.Amount.Sign() <= 0:
		return fmt.Errorf("%w: transfer amount must be positive", domain.ErrInvalid)
	case ev.Direction != domain.Incoming && ev.Direction != domain.Outgoing:
		return fmt.Errorf("%w: unknown transfer direction %q", domain.ErrInvalid, ev.Direction)
	case ev.Status != domain.Pending && ev.Status != domain.Confirmed:
		return fmt.Errorf("%w: a transfer is recorded as pending or confirmed, not %q", domain.ErrInvalid, ev.Status)
	case strings.TrimSpace(symbol) == "":
		return fmt.Errorf("%w: transfer needs a token symbol", domain.ErrInvalid)
	case ev.Token == "" || ev.From == "" || ev.To == "":
		return fmt.Errorf("%w: transfer needs a token, a sender and a recipient", domain.ErrInvalid)
	}
	return nil
}

// canonical normalises an address the way wallets are stored.
func canonical(a domain.Address) string {
	return domain.CanonicalAddress(a.Type(), string(a))
}

func (s *TransferStore) Record(ctx context.Context, ev domain.TransferEvent, symbol string) (ports.RecordResult, error) {
	if err := validateEvent(ev, symbol); err != nil {
		return ports.RecordResult{}, err
	}
	from, to := canonical(ev.From), canonical(ev.To)
	ours := to
	if ev.Direction == domain.Outgoing {
		ours = from
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ports.RecordResult{}, err
	}
	defer tx.Rollback(ctx)

	// The wallet is ours only if its master is active on this chain.
	var walletID, masterID string
	err = tx.QueryRow(ctx, `SELECT w.id, w.master_id FROM wallets w
	    JOIN master_chains mc ON mc.master_id = w.master_id AND mc.chain_id = $1
	    WHERE w.address = $2`, ev.ChainID, ours).Scan(&walletID, &masterID)
	if errors.Is(err, pgx.ErrNoRows) {
		var known bool
		if qerr := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wallets WHERE address = $1)`, ours).Scan(&known); qerr != nil {
			return ports.RecordResult{}, qerr
		}
		if known {
			return ports.RecordResult{}, fmt.Errorf("%w: %s on chain %d", domain.ErrChainNotActive, ours, ev.ChainID)
		}
		return ports.RecordResult{}, fmt.Errorf("%w: %s", domain.ErrUnknownWallet, ours)
	}
	if err != nil {
		return ports.RecordResult{}, err
	}

	created, err := scanTransfer(tx.QueryRow(ctx, `INSERT INTO transfers
	    (chain_id, master_id, wallet_id, tx_hash, log_index, direction, token, symbol, from_address, to_address,
	     amount, block_number, block_hash, memo, status, confirmed_at)
	    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::numeric,$12,$13,$14,$15::text,
	            CASE WHEN $15::text = 'confirmed' THEN now() END)
	    ON CONFLICT (chain_id, tx_hash, log_index) DO NOTHING
	    RETURNING `+transferCols,
		ev.ChainID, masterID, walletID, ev.TxHash, int32(ev.LogIndex), string(ev.Direction), string(ev.Token), symbol,
		from, to, ev.Amount.String(), int64(ev.BlockNum), ev.BlockHash, ev.Memo, string(ev.Status)))
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return ports.RecordResult{}, err
		}
		return ports.RecordResult{Transfer: created, Created: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ports.RecordResult{}, err
	}

	// Already known: lock it, check it is the same transfer, and apply what is new.
	existing, err := lockTransfer(ctx, tx, ev.ChainID, ev.TxHash, ev.LogIndex)
	if err != nil {
		return ports.RecordResult{}, err
	}
	if existing.WalletID != walletID || existing.Direction != ev.Direction || existing.Token != string(ev.Token) ||
		existing.From != from || existing.To != to || existing.Amount.Cmp(ev.Amount) != 0 {
		return ports.RecordResult{}, fmt.Errorf("%w: chain %d tx %s log %d", domain.ErrTransferMismatch, ev.ChainID, ev.TxHash, ev.LogIndex)
	}

	changed := false
	update := func(sql string, args ...any) error {
		next, err := scanTransfer(tx.QueryRow(ctx, sql+` RETURNING `+transferCols, args...))
		if err != nil {
			return err
		}
		existing, changed = next, true
		return nil
	}
	movedBlock := ev.BlockNum != existing.BlockNumber || (ev.BlockHash != "" && ev.BlockHash != existing.BlockHash)

	switch existing.Status {
	case domain.TransferDropped:
		// Seen again after a re-org: it is pending once more, in its new block.
		err = update(`UPDATE transfers SET status = 'pending', block_number = $2, block_hash = $3 WHERE id = $1`,
			existing.ID, int64(ev.BlockNum), keepHash(ev.BlockHash, existing.BlockHash))
	case domain.TransferPending:
		if movedBlock {
			err = update(`UPDATE transfers SET block_number = $2, block_hash = $3 WHERE id = $1`,
				existing.ID, int64(ev.BlockNum), keepHash(ev.BlockHash, existing.BlockHash))
		}
	}
	if err != nil {
		return ports.RecordResult{}, err
	}
	if ev.Status == domain.Confirmed && existing.Status == domain.TransferPending {
		if err := update(`UPDATE transfers SET status = 'confirmed', confirmed_at = now() WHERE id = $1`, existing.ID); err != nil {
			return ports.RecordResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return ports.RecordResult{}, err
	}
	return ports.RecordResult{Transfer: existing, Changed: changed}, nil
}

func keepHash(incoming, existing string) string {
	if incoming != "" {
		return incoming
	}
	return existing
}

func lockTransfer(ctx context.Context, tx pgx.Tx, chainID int64, txHash string, logIndex uint) (domain.Transfer, error) {
	t, err := scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers
	    WHERE chain_id = $1 AND tx_hash = $2 AND log_index = $3 FOR UPDATE`, chainID, txHash, int32(logIndex)))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Transfer{}, fmt.Errorf("%w: chain %d tx %s log %d", domain.ErrNotFound, chainID, txHash, logIndex)
	}
	return t, err
}

func (s *TransferStore) Confirm(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error) {
	return s.transition(ctx, chainID, txHash, logIndex, func(t domain.Transfer) (string, error) {
		switch t.Status {
		case domain.TransferConfirmed:
			return "", nil
		case domain.TransferDropped:
			return "", fmt.Errorf("%w: chain %d tx %s log %d", domain.ErrTransferDropped, chainID, txHash, logIndex)
		}
		return `UPDATE transfers SET status = 'confirmed', confirmed_at = now() WHERE id = $1`, nil
	})
}

func (s *TransferStore) Drop(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error) {
	return s.transition(ctx, chainID, txHash, logIndex, func(t domain.Transfer) (string, error) {
		switch t.Status {
		case domain.TransferDropped:
			return "", nil
		case domain.TransferConfirmed:
			return "", fmt.Errorf("%w: chain %d tx %s log %d", domain.ErrTransferFinal, chainID, txHash, logIndex)
		}
		return `UPDATE transfers SET status = 'dropped', dropped_at = now() WHERE id = $1`, nil
	})
}

// transition locks a transfer and applies the update decide returns (none when it
// returns an empty statement: the transfer is already where the caller wants it).
func (s *TransferStore) transition(ctx context.Context, chainID int64, txHash string, logIndex uint, decide func(domain.Transfer) (string, error)) (domain.Transfer, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Transfer{}, err
	}
	defer tx.Rollback(ctx)

	t, err := lockTransfer(ctx, tx, chainID, txHash, logIndex)
	if err != nil {
		return domain.Transfer{}, err
	}
	sql, err := decide(t)
	if err != nil {
		return domain.Transfer{}, err
	}
	if sql != "" {
		if t, err = scanTransfer(tx.QueryRow(ctx, sql+` RETURNING `+transferCols, t.ID)); err != nil {
			return domain.Transfer{}, err
		}
	}
	return t, tx.Commit(ctx)
}

func (s *TransferStore) GetTransfer(ctx context.Context, chainID int64, txHash string, logIndex uint) (domain.Transfer, error) {
	t, err := scanTransfer(s.pool.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers
	    WHERE chain_id = $1 AND tx_hash = $2 AND log_index = $3`, chainID, txHash, int32(logIndex)))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Transfer{}, fmt.Errorf("%w: chain %d tx %s log %d", domain.ErrNotFound, chainID, txHash, logIndex)
	}
	return t, err
}

func (s *TransferStore) ListTransfers(ctx context.Context, walletID string, limit int) ([]domain.Transfer, error) {
	if !isUUID(walletID) {
		return nil, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+transferCols+` FROM transfers WHERE wallet_id = $1
	    ORDER BY detected_at DESC, id LIMIT $2`, walletID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *TransferStore) CreditConfirmed(ctx context.Context, limit int, credit ports.CreditFunc) (int, error) {
	credited := 0
	for credited < limit {
		done, err := s.creditOne(ctx, credit)
		if err != nil {
			return credited, err
		}
		if !done {
			break
		}
		credited++
	}
	return credited, nil
}

// creditOne claims the oldest confirmed, uncredited incoming transfer, hands it to
// credit, and records the ledger id, in one transaction. The row stays locked while
// the ledger is called, so no other worker can take it; SKIP LOCKED lets them take
// the next one instead. If the commit fails after the ledger accepted the credit, the
// next attempt sends the same reference, which the ledger answers without crediting again.
func (s *TransferStore) creditOne(ctx context.Context, credit ports.CreditFunc) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	t, err := scanTransfer(tx.QueryRow(ctx, `SELECT `+transferCols+` FROM transfers
	    WHERE status = 'confirmed' AND direction = 'incoming' AND credited_at IS NULL
	      AND EXISTS (SELECT 1 FROM wallet_ledger_balances b WHERE b.wallet_id = transfers.wallet_id AND b.currency = transfers.symbol)
	    ORDER BY confirmed_at, id LIMIT 1 FOR UPDATE SKIP LOCKED`))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	ledgerID, err := credit(ctx, t)
	if err != nil {
		return false, fmt.Errorf("crediting %s: %w", t.LedgerReference, err)
	}
	if ledgerID == "" {
		return false, fmt.Errorf("crediting %s: the ledger returned no transaction id", t.LedgerReference)
	}
	if _, err := tx.Exec(ctx, `UPDATE transfers SET credited_at = now(), ledger_transaction_id = $2 WHERE id = $1`, t.ID, ledgerID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
