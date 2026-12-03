package application

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// queue is a TransferRepository that only knows CreditConfirmed: a list of confirmed
// transfers handed over in order, stopping at the first failure like the real one.
type queue struct {
	ports.TransferRepository
	mu      sync.Mutex
	pending []domain.Transfer
	done    []string
	batches []int
}

func (q *queue) CreditConfirmed(ctx context.Context, limit int, credit ports.CreditFunc) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.batches = append(q.batches, limit)
	n := 0
	for n < limit && len(q.pending) > 0 {
		t := q.pending[0]
		id, err := credit(ctx, t)
		if err != nil {
			return n, fmt.Errorf("crediting %s: %w", t.LedgerReference, err)
		}
		q.done = append(q.done, t.LedgerReference+"="+id)
		q.pending = q.pending[1:]
		n++
	}
	return n, nil
}

type balances struct {
	ports.WalletRepository
	byWallet map[string]string
}

func (b balances) LedgerBalance(_ context.Context, walletID, currency string) (string, error) {
	if id, ok := b.byWallet[walletID+"/"+currency]; ok {
		return id, nil
	}
	return "", fmt.Errorf("%w: no balance", domain.ErrNotFound)
}

type fakeLedger struct {
	mu   sync.Mutex
	got  []ports.Deposit
	fail func(ports.Deposit) error
}

func (l *fakeLedger) Deposit(_ context.Context, d ports.Deposit) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		if err := l.fail(d); err != nil {
			return "", err
		}
	}
	l.got = append(l.got, d)
	return "txn_" + d.Reference, nil
}

func transfer(n int, wallet, symbol string, amount int64) domain.Transfer {
	return domain.Transfer{
		ChainID: 8453, TxHash: fmt.Sprintf("0x%d", n), WalletID: wallet, Symbol: symbol, Amount: big.NewInt(amount),
		LedgerReference: fmt.Sprintf("deposit:8453:0x%d:0", n), From: "0xfrom", To: "0xto",
	}
}

func newCrediter(q *queue, l *fakeLedger) *LedgerCrediter {
	return NewLedgerCrediter(q, balances{byWallet: map[string]string{"w1/USDC": "bln_1", "w2/USDC": "bln_2"}}, l, recChains)
}

func TestCrediter_SendsEachDepositWithItsReferenceBalanceAndPrecision(t *testing.T) {
	q := &queue{pending: []domain.Transfer{transfer(1, "w1", "USDC", 25_000_000), transfer(2, "w2", "USDC", 7)}}
	l := &fakeLedger{}
	n, err := newCrediter(q, l).CreditPending(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("credited %d, %v", n, err)
	}
	d := l.got[0]
	if d.Reference != "deposit:8453:0x1:0" || d.BalanceID != "bln_1" || d.Currency != "USDC" || d.Amount.Int64() != 25_000_000 || d.Decimals != 6 {
		t.Errorf("deposit = %+v", d)
	}
	if l.got[1].BalanceID != "bln_2" {
		t.Errorf("second deposit went to %s", l.got[1].BalanceID)
	}
	if fmt.Sprint(q.done) != "[deposit:8453:0x1:0=txn_deposit:8453:0x1:0 deposit:8453:0x2:0=txn_deposit:8453:0x2:0]" {
		t.Errorf("recorded %v", q.done)
	}
}

func TestCrediter_StopsAtTheFirstFailureAndRetriesItNextTime(t *testing.T) {
	q := &queue{pending: []domain.Transfer{transfer(1, "w1", "USDC", 1), transfer(2, "w1", "USDC", 2), transfer(3, "w1", "USDC", 3)}}
	down := true
	l := &fakeLedger{fail: func(d ports.Deposit) error {
		if down && d.Reference == "deposit:8453:0x2:0" {
			return errors.New("ledger is down")
		}
		return nil
	}}
	c := newCrediter(q, l)

	n, err := c.CreditPending(context.Background())
	if err == nil || n != 1 || len(q.pending) != 2 {
		t.Fatalf("credited %d, err %v, %d left; want 1, an error, 2 left", n, err, len(q.pending))
	}
	down = false
	if n, err := c.CreditPending(context.Background()); err != nil || n != 2 || len(q.pending) != 0 {
		t.Fatalf("recovery: credited %d, %v, %d left", n, err, len(q.pending))
	}
}

func TestCrediter_ADepositOnAnUnconfiguredChainOrTokenIsAnError(t *testing.T) {
	for name, tr := range map[string]domain.Transfer{
		"chain":   {ChainID: 1, Symbol: "USDC", WalletID: "w1", Amount: big.NewInt(1), LedgerReference: "r"},
		"symbol":  {ChainID: 8453, Symbol: "DOGE", WalletID: "w1", Amount: big.NewInt(1), LedgerReference: "r"},
		"balance": transfer(1, "nobody", "USDC", 1),
	} {
		q := &queue{pending: []domain.Transfer{tr}}
		l := &fakeLedger{}
		if _, err := newCrediter(q, l).CreditPending(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
		if len(l.got) != 0 {
			t.Errorf("%s: the ledger was called", name)
		}
	}
}

func TestCrediter_KeepsGoingInBatchesUntilNothingIsLeft(t *testing.T) {
	q := &queue{}
	for i := 0; i < crediterBatch*2+3; i++ {
		q.pending = append(q.pending, transfer(i, "w1", "USDC", 1))
	}
	n, err := newCrediter(q, &fakeLedger{}).CreditPending(context.Background())
	if err != nil || n != crediterBatch*2+3 {
		t.Fatalf("credited %d, %v", n, err)
	}
}

func TestCrediter_RunReportsFailuresAndKeepsRetrying(t *testing.T) {
	q := &queue{pending: []domain.Transfer{transfer(1, "w1", "USDC", 1)}}
	var mu sync.Mutex
	calls := 0
	l := &fakeLedger{fail: func(ports.Deposit) error {
		mu.Lock()
		defer mu.Unlock()
		if calls++; calls < 3 {
			return errors.New("ledger is down")
		}
		return nil
	}}
	c := newCrediter(q, l)
	var reported int
	var rmu sync.Mutex
	c.OnError = func(error) { rmu.Lock(); reported++; rmu.Unlock() }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx, 5*time.Millisecond); close(done) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		q.mu.Lock()
		ok := len(q.done) == 1
		q.mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never recovered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop when its context ended")
	}
	rmu.Lock()
	defer rmu.Unlock()
	if reported != 2 {
		t.Errorf("reported %d failures, want the 2 that happened", reported)
	}
}
