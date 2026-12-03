package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/LoopRail/nora/internal/domain"
)

func (s *WalletStore) SetLedgerBalance(ctx context.Context, walletID, currency, ledgerBalanceID string) error {
	currency, ledgerBalanceID = strings.TrimSpace(currency), strings.TrimSpace(ledgerBalanceID)
	if !isUUID(walletID) || currency == "" || ledgerBalanceID == "" {
		return fmt.Errorf("%w: a wallet id, a currency and a ledger balance id are required", domain.ErrInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var current string
	err = tx.QueryRow(ctx, `SELECT ledger_balance_id FROM wallet_ledger_balances WHERE wallet_id = $1 AND currency = $2 FOR UPDATE`,
		walletID, currency).Scan(&current)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx, `INSERT INTO wallet_ledger_balances (wallet_id, currency, ledger_balance_id) VALUES ($1,$2,$3)`,
			walletID, currency, ledgerBalanceID); err != nil {
			if pe := pgError(err); pe != nil && pe.Code == codeForeignKey {
				return fmt.Errorf("%w: wallet %s", domain.ErrNotFound, walletID)
			}
			return err
		}
	case err != nil:
		return err
	case current == ledgerBalanceID:
		return nil
	default:
		// Moving to another balance is safe only if no deposit has been credited yet.
		var credited bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM transfers WHERE wallet_id = $1 AND symbol = $2 AND credited_at IS NOT NULL)`,
			walletID, currency).Scan(&credited); err != nil {
			return err
		}
		if credited {
			return fmt.Errorf("%w: wallet %s already has %s credited to ledger balance %s", domain.ErrAlreadyExists, walletID, currency, current)
		}
		if _, err := tx.Exec(ctx, `UPDATE wallet_ledger_balances SET ledger_balance_id = $3 WHERE wallet_id = $1 AND currency = $2`,
			walletID, currency, ledgerBalanceID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *WalletStore) LedgerBalance(ctx context.Context, walletID, currency string) (string, error) {
	if !isUUID(walletID) {
		return "", fmt.Errorf("%w: no ledger balance for wallet %q", domain.ErrNotFound, walletID)
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT ledger_balance_id FROM wallet_ledger_balances WHERE wallet_id = $1 AND currency = $2`,
		walletID, currency).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: no %s ledger balance for wallet %s", domain.ErrNotFound, currency, walletID)
	}
	return id, err
}
