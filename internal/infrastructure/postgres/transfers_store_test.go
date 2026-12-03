package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/domain"
)

const tokenAddr = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"

func evt(chain int64, tx string, log uint, to string, amount int64, status domain.EventStatus) domain.TransferEvent {
	return domain.TransferEvent{
		TxHash: tx, LogIndex: log, ChainID: chain, Token: tokenAddr,
		From: domain.Address(evmAddr(900)), To: domain.Address(to), Amount: big.NewInt(amount),
		BlockNum: 100, BlockHash: "0xblock1", Direction: domain.Incoming, Status: status,
	}
}

// transferFixture: an EVM master active on Base and Celo, and one wallet.
func transferFixture(t *testing.T) (fixture, domain.MasterWallet, domain.Wallet) {
	f := newFixture(t)
	m := f.evmMaster(t, "acme", "acme", 8453, 42220)
	w := f.wallet(t, m.ID, "user-1", counting(100))
	// Deposits are only credited to a wallet that has a ledger balance.
	if err := f.wallets.SetLedgerBalance(ctx, w.ID, "USDC", "bln_"+w.ID); err != nil {
		t.Fatal(err)
	}
	return f, m, w
}

func TestRecord_CreatesOnceAndIsIdempotent(t *testing.T) {
	f, m, w := transferFixture(t)
	ev := evt(8453, "0xabc", 0, w.Address, 5_000_000, domain.Pending)

	first, err := f.transfers.Record(ctx, ev, "USDC")
	if err != nil || !first.Created || first.Changed {
		t.Fatalf("first report: %+v, %v", first, err)
	}
	tr := first.Transfer
	if tr.WalletID != w.ID || tr.MasterID != m.ID || tr.Amount.Int64() != 5_000_000 || tr.Status != domain.TransferPending ||
		tr.Symbol != "USDC" || tr.LedgerReference != "deposit:8453:0xabc:0" || tr.Credited() || tr.Direction != domain.Incoming {
		t.Fatalf("transfer = %+v", tr)
	}

	// The live feed, the gap fill and a restart can all report it again.
	for i := 0; i < 5; i++ {
		again, err := f.transfers.Record(ctx, ev, "USDC")
		if err != nil || again.Created || again.Changed || again.Transfer.ID != tr.ID {
			t.Fatalf("report #%d: %+v, %v; it must be a silent no-op", i+2, again, err)
		}
	}
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM transfers`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestRecord_ManyReportersAtOnceCreateExactlyOne(t *testing.T) {
	f, _, w := transferFixture(t)
	ev := evt(8453, "0xrace", 3, w.Address, 1, domain.Pending)

	var created atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := f.transfers.Record(ctx, ev, "USDC")
			if err != nil {
				t.Error(err)
				return
			}
			if res.Created {
				created.Add(1)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Errorf("%d reporters were told they created it, want exactly 1", created.Load())
	}
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM transfers`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestRecord_DifferentPositionsAreDifferentTransfers(t *testing.T) {
	f, _, w := transferFixture(t)
	for _, ev := range []domain.TransferEvent{
		evt(8453, "0xabc", 0, w.Address, 1, domain.Pending),
		evt(8453, "0xabc", 1, w.Address, 1, domain.Pending),  // another log in the same transaction
		evt(42220, "0xabc", 0, w.Address, 1, domain.Pending), // the same hash on another chain
		evt(8453, "0xdef", 0, w.Address, 1, domain.Pending),
	} {
		res, err := f.transfers.Record(ctx, ev, "USDC")
		if err != nil || !res.Created || res.Transfer.WalletID != w.ID {
			t.Errorf("%s/%d/%d: %+v, %v", ev.TxHash, ev.ChainID, ev.LogIndex, res, err)
		}
	}
	list, _ := f.transfers.ListTransfers(ctx, w.ID, 0)
	if len(list) != 4 {
		t.Errorf("one wallet, four transfers (on two chains): got %d", len(list))
	}
}

func TestRecord_AmountsAreExact(t *testing.T) {
	f, _, w := transferFixture(t)
	maxUint256 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	ev := evt(8453, "0xbig", 0, w.Address, 1, domain.Pending)
	ev.Amount = maxUint256
	res, err := f.transfers.Record(ctx, ev, "USDC")
	if err != nil || res.Transfer.Amount.Cmp(maxUint256) != 0 {
		t.Fatalf("stored %v, %v", res.Transfer.Amount, err)
	}
	ev = evt(8453, "0xtoobig", 0, w.Address, 1, domain.Pending)
	ev.Amount = new(big.Int).Lsh(maxUint256, 8)
	if _, err := f.transfers.Record(ctx, ev, "USDC"); err == nil {
		t.Error("an amount beyond uint256 must be refused, not truncated")
	}
}

func TestRecord_WalletMatchingIgnoresEVMAddressCase(t *testing.T) {
	f, m, _ := transferFixture(t)
	w := f.wallet(t, m.ID, "user-letters", counting(0xabcdef00)) // an address with letters, so case matters
	checksummed := common.HexToAddress(w.Address).Hex()
	if checksummed == w.Address {
		t.Fatal("test address has no letters to change case on")
	}
	res, err := f.transfers.Record(ctx, evt(8453, "0xcase", 0, checksummed, 1, domain.Pending), "USDC")
	if err != nil || res.Transfer.WalletID != w.ID || res.Transfer.To != w.Address {
		t.Errorf("%+v, %v", res.Transfer, err)
	}
	// The same transfer reported with the other casing is the same transfer.
	again, err := f.transfers.Record(ctx, evt(8453, "0xcase", 0, w.Address, 1, domain.Pending), "USDC")
	if err != nil || again.Created {
		t.Errorf("%+v, %v", again, err)
	}
}

func TestRecord_OutgoingTransfersBelongToTheSender(t *testing.T) {
	f, _, w := transferFixture(t)
	ev := evt(8453, "0xout", 0, evmAddr(777), 9, domain.Pending)
	ev.Direction = domain.Outgoing
	ev.From = domain.Address(w.Address)
	res, err := f.transfers.Record(ctx, ev, "USDC")
	if err != nil || res.Transfer.WalletID != w.ID || res.Transfer.Direction != domain.Outgoing {
		t.Errorf("%+v, %v", res.Transfer, err)
	}
}

func TestRecord_UnknownWalletAndInactiveChainAreDistinctErrors(t *testing.T) {
	f, m, w := transferFixture(t)

	_, err := f.transfers.Record(ctx, evt(8453, "0x1", 0, evmAddr(424242), 1, domain.Pending), "USDC")
	wantIs(t, err, domain.ErrUnknownWallet, "an address that is not ours")

	// Ours, but its master is not active on that chain: a configuration problem to surface.
	_, err = f.transfers.Record(ctx, evt(1, "0x2", 0, w.Address, 1, domain.Pending), "USDC")
	wantIs(t, err, domain.ErrChainNotActive, "a chain the master does not use")
	if errors.Is(err, domain.ErrUnknownWallet) {
		t.Error("an inactive chain must not look like an unknown wallet")
	}

	// A disabled chain still has its row, so a late report there is recorded, not lost.
	f.wallets.DisableChain(ctx, m.ID, 42220)
	if _, err := f.transfers.Record(ctx, evt(42220, "0x3", 0, w.Address, 1, domain.Pending), "USDC"); err != nil {
		t.Errorf("a transfer on a disabled chain must still be recorded: %v", err)
	}
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM transfers`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows; the two refused transfers must leave nothing behind", n)
	}
}

func TestRecord_RejectsMalformedEvents(t *testing.T) {
	f, _, w := transferFixture(t)
	good := evt(8453, "0xok", 0, w.Address, 5, domain.Pending)
	for name, mutate := range map[string]func(*domain.TransferEvent){
		"no hash":        func(e *domain.TransferEvent) { e.TxHash = "" },
		"no chain":       func(e *domain.TransferEvent) { e.ChainID = 0 },
		"nil amount":     func(e *domain.TransferEvent) { e.Amount = nil },
		"zero amount":    func(e *domain.TransferEvent) { e.Amount = big.NewInt(0) },
		"negative":       func(e *domain.TransferEvent) { e.Amount = big.NewInt(-1) },
		"no direction":   func(e *domain.TransferEvent) { e.Direction = "" },
		"dropped status": func(e *domain.TransferEvent) { e.Status = "dropped" },
		"no token":       func(e *domain.TransferEvent) { e.Token = "" },
		"no recipient":   func(e *domain.TransferEvent) { e.To = "" },
	} {
		ev := good
		mutate(&ev)
		_, err := f.transfers.Record(ctx, ev, "USDC")
		wantIs(t, err, domain.ErrInvalid, name)
	}
	_, err := f.transfers.Record(ctx, good, " ")
	wantIs(t, err, domain.ErrInvalid, "no symbol")
}

func TestRecord_PromotesPendingToConfirmedAndNeverBackwards(t *testing.T) {
	f, _, w := transferFixture(t)
	pending := evt(8453, "0xp", 0, w.Address, 5, domain.Pending)
	confirmed := evt(8453, "0xp", 0, w.Address, 5, domain.Confirmed)

	f.transfers.Record(ctx, pending, "USDC")
	res, err := f.transfers.Record(ctx, confirmed, "USDC")
	if err != nil || res.Created || !res.Changed || res.Transfer.Status != domain.TransferConfirmed || res.Transfer.ConfirmedAt == nil {
		t.Fatalf("promotion: %+v, %v", res, err)
	}
	// A late, stale "pending" report must not undo a confirmation.
	res, err = f.transfers.Record(ctx, pending, "USDC")
	if err != nil || res.Changed || res.Transfer.Status != domain.TransferConfirmed {
		t.Errorf("a stale pending report: %+v, %v", res, err)
	}

	// Seen for the first time already confirmed (gap fill after a long outage).
	direct, err := f.transfers.Record(ctx, evt(8453, "0xd", 0, w.Address, 5, domain.Confirmed), "USDC")
	if err != nil || !direct.Created || direct.Transfer.Status != domain.TransferConfirmed || direct.Transfer.ConfirmedAt == nil {
		t.Errorf("created confirmed: %+v, %v", direct, err)
	}
}

func TestRecord_SurvivesAReorg(t *testing.T) {
	f, _, w := transferFixture(t)
	ev := evt(8453, "0xre", 0, w.Address, 5, domain.Pending)
	f.transfers.Record(ctx, ev, "USDC")

	// Re-mined into another block while still pending: the block moves.
	moved := ev
	moved.BlockNum, moved.BlockHash = 103, "0xblock2"
	res, err := f.transfers.Record(ctx, moved, "USDC")
	if err != nil || !res.Changed || res.Transfer.BlockNumber != 103 || res.Transfer.BlockHash != "0xblock2" {
		t.Fatalf("moved block: %+v, %v", res, err)
	}

	// Dropped, then seen again: pending once more, with no leftover drop marker.
	if _, err := f.transfers.Drop(ctx, 8453, "0xre", 0); err != nil {
		t.Fatal(err)
	}
	again := ev
	again.BlockNum, again.BlockHash = 110, "0xblock3"
	res, err = f.transfers.Record(ctx, again, "USDC")
	if err != nil || !res.Changed || res.Transfer.Status != domain.TransferPending || res.Transfer.DroppedAt != nil || res.Transfer.BlockNumber != 110 {
		t.Fatalf("seen again after a drop: %+v, %v", res, err)
	}

	// Dropped, then seen again already confirmed: ends confirmed in one call.
	f.transfers.Drop(ctx, 8453, "0xre", 0)
	conf := again
	conf.Status = domain.Confirmed
	res, err = f.transfers.Record(ctx, conf, "USDC")
	if err != nil || res.Transfer.Status != domain.TransferConfirmed || res.Transfer.DroppedAt != nil {
		t.Fatalf("dropped then confirmed: %+v, %v", res, err)
	}

	// An event without a block hash must not erase the known one.
	blank := evt(8453, "0xblank", 0, w.Address, 1, domain.Pending)
	f.transfers.Record(ctx, blank, "USDC")
	blank.BlockHash, blank.BlockNum = "", 120
	res, _ = f.transfers.Record(ctx, blank, "USDC")
	if res.Transfer.BlockHash != "0xblock1" || res.Transfer.BlockNumber != 120 {
		t.Errorf("block hash %q, number %d", res.Transfer.BlockHash, res.Transfer.BlockNumber)
	}
}

func TestRecord_RefusesAContradictingReport(t *testing.T) {
	f, m, w := transferFixture(t)
	other := f.wallet(t, m.ID, "user-2", counting(100))
	ev := evt(8453, "0xc", 0, w.Address, 5, domain.Pending)
	f.transfers.Record(ctx, ev, "USDC")

	for name, mutate := range map[string]func(*domain.TransferEvent){
		"another amount":    func(e *domain.TransferEvent) { e.Amount = big.NewInt(6) },
		"another recipient": func(e *domain.TransferEvent) { e.To = domain.Address(other.Address) },
		"another sender":    func(e *domain.TransferEvent) { e.From = domain.Address(evmAddr(901)) },
		"another token":     func(e *domain.TransferEvent) { e.Token = "0xdeadbeef00000000000000000000000000000000" },
	} {
		bad := ev
		mutate(&bad)
		_, err := f.transfers.Record(ctx, bad, "USDC")
		wantIs(t, err, domain.ErrTransferMismatch, name)
	}
	got, _ := f.transfers.GetTransfer(ctx, 8453, "0xc", 0)
	if got.Amount.Int64() != 5 || got.WalletID != w.ID {
		t.Errorf("the recorded transfer was altered: %+v", got)
	}
}

func TestConfirmAndDrop(t *testing.T) {
	f, _, w := transferFixture(t)
	f.transfers.Record(ctx, evt(8453, "0xa", 0, w.Address, 1, domain.Pending), "USDC")
	f.transfers.Record(ctx, evt(8453, "0xb", 0, w.Address, 1, domain.Pending), "USDC")

	for i := 0; i < 3; i++ {
		tr, err := f.transfers.Confirm(ctx, 8453, "0xa", 0)
		if err != nil || tr.Status != domain.TransferConfirmed || tr.ConfirmedAt == nil {
			t.Fatalf("confirm #%d: %+v, %v", i+1, tr, err)
		}
	}
	_, err := f.transfers.Drop(ctx, 8453, "0xa", 0)
	wantIs(t, err, domain.ErrTransferFinal, "dropping a confirmed transfer")

	for i := 0; i < 3; i++ {
		tr, err := f.transfers.Drop(ctx, 8453, "0xb", 0)
		if err != nil || tr.Status != domain.TransferDropped || tr.DroppedAt == nil {
			t.Fatalf("drop #%d: %+v, %v", i+1, tr, err)
		}
	}
	_, err = f.transfers.Confirm(ctx, 8453, "0xb", 0)
	wantIs(t, err, domain.ErrTransferDropped, "confirming a dropped transfer")

	_, err = f.transfers.Confirm(ctx, 8453, "0xnone", 0)
	wantIs(t, err, domain.ErrNotFound, "confirming an unknown transfer")
	_, err = f.transfers.Drop(ctx, 8453, "0xnone", 0)
	wantIs(t, err, domain.ErrNotFound, "dropping an unknown transfer")
	_, err = f.transfers.GetTransfer(ctx, 8453, "0xnone", 0)
	wantIs(t, err, domain.ErrNotFound, "getting an unknown transfer")
}

func TestListTransfers_NewestFirstWithALimit(t *testing.T) {
	f, _, w := transferFixture(t)
	for i := 0; i < 5; i++ {
		f.transfers.Record(ctx, evt(8453, fmt.Sprintf("0x%d", i), 0, w.Address, 1, domain.Pending), "USDC")
	}
	got, err := f.transfers.ListTransfers(ctx, w.ID, 3)
	if err != nil || len(got) != 3 {
		t.Fatalf("%d, %v", len(got), err)
	}
	if got[0].TxHash != "0x4" {
		t.Errorf("newest first, got %s first", got[0].TxHash)
	}
	if none, _ := f.transfers.ListTransfers(ctx, "junk", 10); len(none) != 0 {
		t.Error("an unknown wallet has no transfers")
	}
}

// --- crediting the ledger ---------------------------------------------------------------------

func confirmedTransfers(t *testing.T, f fixture, w domain.Wallet, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := f.transfers.Record(ctx, evt(8453, fmt.Sprintf("0x%03d", i), 0, w.Address, int64(i+1), domain.Confirmed), "USDC"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreditConfirmed_CreditsOnlyConfirmedIncomingOldestFirst(t *testing.T) {
	f, _, w := transferFixture(t)
	f.transfers.Record(ctx, evt(8453, "0xpending", 0, w.Address, 1, domain.Pending), "USDC")
	out := evt(8453, "0xout", 0, evmAddr(5), 1, domain.Confirmed)
	out.Direction, out.From = domain.Outgoing, domain.Address(w.Address)
	f.transfers.Record(ctx, out, "USDC")
	confirmedTransfers(t, f, w, 3)

	var seen []string
	n, err := f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		seen = append(seen, tr.TxHash)
		if tr.LedgerReference != fmt.Sprintf("deposit:8453:%s:0", tr.TxHash) {
			t.Errorf("reference = %s", tr.LedgerReference)
		}
		return "txn_" + tr.TxHash, nil
	})
	if err != nil || n != 3 || fmt.Sprint(seen) != "[0x000 0x001 0x002]" {
		t.Fatalf("credited %d %v, %v", n, seen, err)
	}
	got, _ := f.transfers.GetTransfer(ctx, 8453, "0x001", 0)
	if !got.Credited() || got.LedgerTransactionID != "txn_0x001" {
		t.Errorf("credited transfer = %+v", got)
	}
	for _, h := range []string{"0xpending", "0xout"} {
		g, _ := f.transfers.GetTransfer(ctx, 8453, h, 0)
		if g.Credited() {
			t.Errorf("%s must not be credited", h)
		}
	}

	// Nothing is credited twice.
	n, err = f.transfers.CreditConfirmed(ctx, 10, func(context.Context, domain.Transfer) (string, error) {
		t.Error("credit called with nothing left to credit")
		return "x", nil
	})
	if err != nil || n != 0 {
		t.Errorf("second run: %d, %v", n, err)
	}

	// A pending transfer becomes creditable once confirmed.
	f.transfers.Confirm(ctx, 8453, "0xpending", 0)
	n, _ = f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) { return "late", nil })
	if n != 1 {
		t.Errorf("after confirming: %d", n)
	}
}

func TestCreditConfirmed_RespectsTheLimit(t *testing.T) {
	f, _, w := transferFixture(t)
	confirmedTransfers(t, f, w, 5)
	ok := func(_ context.Context, tr domain.Transfer) (string, error) { return "t", nil }
	if n, _ := f.transfers.CreditConfirmed(ctx, 2, ok); n != 2 {
		t.Errorf("limit 2 credited %d", n)
	}
	if n, _ := f.transfers.CreditConfirmed(ctx, 0, ok); n != 0 {
		t.Errorf("limit 0 credited %d", n)
	}
	if n, _ := f.transfers.CreditConfirmed(ctx, 100, ok); n != 3 {
		t.Errorf("the rest: %d", n)
	}
}

func TestCreditConfirmed_AFailureLeavesTheTransferForARetry(t *testing.T) {
	f, _, w := transferFixture(t)
	confirmedTransfers(t, f, w, 3)
	boom := errors.New("blnk is down")

	calls := 0
	n, err := f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		calls++
		if tr.TxHash == "0x001" {
			return "", boom
		}
		return "t_" + tr.TxHash, nil
	})
	wantIs(t, err, boom, "the ledger failing")
	if n != 1 || calls != 2 {
		t.Errorf("credited %d after %d calls; it must stop at the first failure", n, calls)
	}
	failed, _ := f.transfers.GetTransfer(ctx, 8453, "0x001", 0)
	if failed.Credited() {
		t.Error("a failed credit must leave the transfer uncredited")
	}

	// Retried with the same reference, so a ledger that already took it cannot credit twice.
	var refs []string
	n, err = f.transfers.CreditConfirmed(ctx, 10, func(_ context.Context, tr domain.Transfer) (string, error) {
		refs = append(refs, tr.LedgerReference)
		return "t2_" + tr.TxHash, nil
	})
	if err != nil || n != 2 || fmt.Sprint(refs) != "[deposit:8453:0x001:0 deposit:8453:0x002:0]" {
		t.Errorf("retry: %d %v, %v", n, refs, err)
	}

	// A ledger answer with no id cannot be recorded as success.
	f2, _, w2 := transferFixture(t)
	confirmedTransfers(t, f2, w2, 1)
	_, err = f2.transfers.CreditConfirmed(ctx, 1, func(context.Context, domain.Transfer) (string, error) { return "", nil })
	if err == nil {
		t.Error("an empty ledger id must be an error")
	}
	g, _ := f2.transfers.GetTransfer(ctx, 8453, "0x000", 0)
	if g.Credited() {
		t.Error("an empty ledger id must not mark the transfer credited")
	}
}

func TestCreditConfirmed_WorkersRunningTogetherCreditEachTransferOnce(t *testing.T) {
	f, _, w := transferFixture(t)
	const total = 40
	confirmedTransfers(t, f, w, total)

	var mu sync.Mutex
	credits := map[string]int{}
	var wg sync.WaitGroup
	for worker := 0; worker < 6; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.transfers.CreditConfirmed(ctx, total, func(_ context.Context, tr domain.Transfer) (string, error) {
				mu.Lock()
				credits[tr.LedgerReference]++
				mu.Unlock()
				return "t_" + tr.TxHash, nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if len(credits) != total {
		t.Errorf("%d transfers credited, want %d", len(credits), total)
	}
	for ref, n := range credits {
		if n != 1 {
			t.Errorf("%s was credited %d times", ref, n)
		}
	}
	var uncredited int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM transfers WHERE credited_at IS NULL`).Scan(&uncredited)
	if uncredited != 0 {
		t.Errorf("%d left uncredited", uncredited)
	}
}
