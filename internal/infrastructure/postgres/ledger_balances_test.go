package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
)

func TestLedgerBalance_SetAndGet(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)
	w := f.wallet(t, m.ID, "user-1", counting(1))

	if _, err := f.wallets.LedgerBalance(ctx, w.ID, "USDC"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unset balance err = %v, want ErrNotFound", err)
	}
	if err := f.wallets.SetLedgerBalance(ctx, w.ID, "USDC", "bln_1"); err != nil {
		t.Fatal(err)
	}
	if got, err := f.wallets.LedgerBalance(ctx, w.ID, "USDC"); err != nil || got != "bln_1" {
		t.Fatalf("balance = %q, %v", got, err)
	}
	// Per currency: another currency has none.
	if _, err := f.wallets.LedgerBalance(ctx, w.ID, "EURC"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("other currency err = %v", err)
	}
	// Setting the same balance again is fine.
	if err := f.wallets.SetLedgerBalance(ctx, w.ID, "USDC", "bln_1"); err != nil {
		t.Errorf("idempotent set: %v", err)
	}
}

func TestLedgerBalance_RejectsBadInputAndUnknownWallets(t *testing.T) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453)
	w := f.wallet(t, m.ID, "user-1", counting(1))
	for name, args := range map[string][3]string{
		"empty currency": {w.ID, "", "b"}, "empty balance": {w.ID, "USDC", " "}, "not a uuid": {"nope", "USDC", "b"},
	} {
		if err := f.wallets.SetLedgerBalance(ctx, args[0], args[1], args[2]); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if err := f.wallets.SetLedgerBalance(ctx, "00000000-0000-0000-0000-000000000000", "USDC", "b"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown wallet err = %v, want ErrNotFound", err)
	}
	if _, err := f.wallets.LedgerBalance(ctx, "nope", "USDC"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("malformed id err = %v, want ErrNotFound", err)
	}
}

func TestLedgerBalance_CanChangeOnlyBeforeAnythingIsCredited(t *testing.T) {
	f, _, w := transferFixture(t) // balance bln_<wallet id>
	confirmedTransfers(t, f, w, 1)

	// Nothing credited yet: it may be pointed elsewhere.
	if err := f.wallets.SetLedgerBalance(ctx, w.ID, "USDC", "bln_other"); err != nil {
		t.Fatalf("change before any credit: %v", err)
	}
	var credited []string
	if _, err := f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		credited = append(credited, tr.WalletID)
		return "t1", nil
	}); err != nil || len(credited) != 1 {
		t.Fatalf("credit: %v %v", credited, err)
	}

	// Once credited, moving it would split the wallet's money across two balances.
	if err := f.wallets.SetLedgerBalance(ctx, w.ID, "USDC", "bln_third"); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("change after credit err = %v, want ErrAlreadyExists", err)
	}
	if got, _ := f.wallets.LedgerBalance(ctx, w.ID, "USDC"); got != "bln_other" {
		t.Errorf("balance = %q after the refused change", got)
	}
}

// A wallet with no ledger balance must not hold up everybody else's deposits.
func TestCreditConfirmed_SkipsWalletsWithoutABalanceWithoutBlockingOthers(t *testing.T) {
	f, m, withBalance := transferFixture(t)
	without := f.wallet(t, m.ID, "user-2", counting(200))

	// The unmapped wallet's deposit is the oldest.
	f.transfers.Record(ctx, evt(8453, "0xfirst", 0, without.Address, 1, domain.Confirmed), "USDC")
	f.transfers.Record(ctx, evt(8453, "0xsecond", 0, withBalance.Address, 2, domain.Confirmed), "USDC")

	var seen []string
	n, err := f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		seen = append(seen, tr.TxHash)
		return "t", nil
	})
	if err != nil || n != 1 || len(seen) != 1 || seen[0] != "0xsecond" {
		t.Fatalf("credited %d %v, %v; only the mapped wallet's deposit should go", n, seen, err)
	}
	if g, _ := f.transfers.GetTransfer(ctx, 8453, "0xfirst", 0); g.Credited() {
		t.Error("a deposit with no ledger balance was credited")
	}

	// Once the balance is set, the waiting deposit goes through.
	if err := f.wallets.SetLedgerBalance(ctx, without.ID, "USDC", "bln_user2"); err != nil {
		t.Fatal(err)
	}
	seen = nil
	if n, err := f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		seen = append(seen, tr.TxHash)
		return "t2", nil
	}); err != nil || n != 1 || seen[0] != "0xfirst" {
		t.Fatalf("after mapping: %d %v %v", n, seen, err)
	}
}
