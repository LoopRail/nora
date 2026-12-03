package ledger_test

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/infrastructure/ledger"
	"github.com/LoopRail/nora/internal/infrastructure/ledger/ledgertest"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/blnk"
)

func adapter(t *testing.T, srv *ledgertest.Server, source string) *ledger.Blnk {
	t.Helper()
	c, err := blnk.New(blnk.Config{Host: srv.URL, APIKey: "k", TimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	return ledger.NewBlnk(c, source)
}

func dep(ref string) ports.Deposit {
	return ports.Deposit{Reference: ref, BalanceID: "bln_user", Currency: "USDC", Amount: big.NewInt(25_000_000), Decimals: 6}
}

func TestDeposit_SendsTheExactAmountFromTheOutsideWorldToTheBalance(t *testing.T) {
	srv := ledgertest.New(t)
	id, err := adapter(t, srv, "").Deposit(context.Background(), dep("deposit:1:0xabc:0"))
	if err != nil || id != "txn_1" {
		t.Fatalf("id = %q, %v", id, err)
	}
	tx := srv.Transactions()[0]
	if tx.Source != "@world" || tx.Destination != "bln_user" || tx.Currency != "USDC" || tx.Reference != "deposit:1:0xabc:0" {
		t.Errorf("transaction = %+v", tx)
	}
	// 25 USDC is 25_000_000 base units at precision 1_000_000: nothing rounded.
	if tx.PreciseAmount != "25000000" || tx.Precision != 1_000_000 {
		t.Errorf("amount %s at precision %d", tx.PreciseAmount, tx.Precision)
	}
	if !tx.SkipQueue {
		t.Error("the deposit must be applied now, not queued")
	}
}

func TestDeposit_HugeAmountsStayExact(t *testing.T) {
	srv := ledgertest.New(t)
	d := dep("r")
	d.Amount, _ = new(big.Int).SetString("123456789012345678901234567890", 10)
	if _, err := adapter(t, srv, "").Deposit(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := srv.Transactions()[0].PreciseAmount; got != "123456789012345678901234567890" {
		t.Errorf("amount = %s", got)
	}
}

func TestDeposit_CustomSource(t *testing.T) {
	srv := ledgertest.New(t)
	if _, err := adapter(t, srv, "@onchain").Deposit(context.Background(), dep("r")); err != nil {
		t.Fatal(err)
	}
	if got := srv.Transactions()[0].Source; got != "@onchain" {
		t.Errorf("source = %s", got)
	}
}

func TestDeposit_SendingTheSameReferenceTwiceCreditsOnceAndReturnsTheSameId(t *testing.T) {
	srv := ledgertest.New(t)
	a := adapter(t, srv, "")
	first, err := a.Deposit(context.Background(), dep("same"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.Deposit(context.Background(), dep("same"))
	if err != nil || second != first {
		t.Fatalf("second = %q, %v; want %q", second, err, first)
	}
	if n := len(srv.Transactions()); n != 1 {
		t.Errorf("%d transactions recorded, want 1", n)
	}
}

func TestDeposit_ALostReplyIsRecoveredByTheNextAttempt(t *testing.T) {
	srv := ledgertest.New(t)
	srv.LoseNextReplies(1)
	a := adapter(t, srv, "")
	if _, err := a.Deposit(context.Background(), dep("r1")); err == nil {
		t.Fatal("the lost reply should surface as an error so the transfer stays uncredited")
	}
	id, err := a.Deposit(context.Background(), dep("r1"))
	if err != nil || id != "txn_1" {
		t.Fatalf("retry: %q, %v", id, err)
	}
	if n := len(srv.Transactions()); n != 1 {
		t.Errorf("%d transactions; the retry must not credit again", n)
	}
}

func TestDeposit_RejectedOrVoidTransactionsAreErrors(t *testing.T) {
	for _, st := range []string{"REJECTED", "VOID"} {
		srv := ledgertest.New(t)
		srv.SetStatus(st)
		if _, err := adapter(t, srv, "").Deposit(context.Background(), dep("r")); err == nil || !strings.Contains(err.Error(), st) {
			t.Errorf("%s: err = %v", st, err)
		}
	}
}

func TestDeposit_ServerErrorsAreErrors(t *testing.T) {
	srv := ledgertest.New(t)
	srv.FailNext(1)
	if _, err := adapter(t, srv, "").Deposit(context.Background(), dep("r")); err == nil {
		t.Error("a 503 must be an error")
	}
}

func TestDeposit_RefusesBadAmountsWithoutCallingTheLedger(t *testing.T) {
	srv := ledgertest.New(t)
	a := adapter(t, srv, "")
	for name, mut := range map[string]func(*ports.Deposit){
		"nil":            func(d *ports.Deposit) { d.Amount = nil },
		"zero":           func(d *ports.Deposit) { d.Amount = big.NewInt(0) },
		"negative":       func(d *ports.Deposit) { d.Amount = big.NewInt(-1) },
		"decimals < 0":   func(d *ports.Deposit) { d.Decimals = -1 },
		"decimals > 30":  func(d *ports.Deposit) { d.Decimals = 31 },
		"precision wide": func(d *ports.Deposit) { d.Decimals = 25 },
	} {
		d := dep("r")
		mut(&d)
		if _, err := a.Deposit(context.Background(), d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(srv.Transactions()); n != 0 {
		t.Errorf("%d transactions sent for refused deposits", n)
	}
}
