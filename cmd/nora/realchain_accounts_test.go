package main

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
)

const devMnemonic = "test test test test test test test test test test test junk"

// account is one user's deposit account: a derivation index and the address it yields.
type account struct {
	index uint32
	addr  common.Address
	text  string // as the HD wallet hands it out, which is what gets registered to watch
}

func deriveAccounts(t *testing.T, hd *wallet.HD, indexes ...uint32) []account {
	t.Helper()
	out := make([]account, len(indexes))
	for i, idx := range indexes {
		w, err := hd.Derive(idx, domain.EVM)
		if err != nil {
			t.Fatalf("derive %d: %v", idx, err)
		}
		out[i] = account{index: idx, addr: common.HexToAddress(string(w.Address)), text: string(w.Address)}
	}
	return out
}

// Every user gets their own account by derivation index. This runs many of them
// on a real chain: low indexes, large ones, and the very last valid one. Each
// deposit must be credited to exactly the account it was sent to (amounts differ
// per account, so a mix-up cannot go unnoticed), and indexes nobody watches must
// stay silent even when they sit right next to watched ones.
func TestRealChain_ManyIndexDerivedAccounts(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		hd, err := wallet.NewHD(devMnemonic)
		if err != nil {
			t.Fatal(err)
		}

		watchedIdx := append(rangeIdx(0, 40), 1000, 65_535, 1_000_000, wallet.MaxIndex-1, wallet.MaxIndex)
		silentIdx := []uint32{40, 41, 999, 1001, wallet.MaxIndex - 2}
		watched := deriveAccounts(t, hd, watchedIdx...)
		silent := deriveAccounts(t, hd, silentIdx...)

		byAddr := map[common.Address]account{}
		for _, a := range append(append([]account{}, watched...), silent...) {
			if prev, dup := byAddr[a.addr]; dup {
				t.Fatalf("indexes %d and %d share an address", prev.index, a.index)
			}
			byAddr[a.addr] = a
		}
		for _, a := range watched {
			s.ix.watch(a.text)
		}

		// Noise first (siblings that are not watched), so it is processed before the real deposits.
		for _, a := range silent {
			s.tk.transfer(s.payer, a.addr, usdc(1))
		}

		// One deposit per watched account; the amount encodes the index.
		amountFor := func(idx uint32) int64 { return 1_000_000 + int64(idx%100_000)*7 + 3 }
		tx := map[uint32]common.Hash{}
		for _, a := range watched {
			tx[a.index] = s.tk.transfer(s.payer, a.addr, amountFor(a.index)).TxHash
		}

		for _, a := range watched {
			ev := s.ix.waitEvent("the deposit for index", isTx(tx[a.index], domain.Pending))
			if ev.To != lower(a.addr) {
				t.Errorf("index %d: credited to %s, want %s", a.index, ev.To, lower(a.addr))
			}
			if ev.Amount.Cmp(big.NewInt(amountFor(a.index))) != 0 {
				t.Errorf("index %d: amount %s, want %d", a.index, ev.Amount, amountFor(a.index))
			}
			if got := byAddr[common.HexToAddress(string(ev.To))].index; got != a.index {
				t.Errorf("event for %s maps back to index %d, want %d", ev.To, got, a.index)
			}
		}

		pending := 0
		for _, e := range s.ix.snapshot() {
			if e.Status != domain.Pending {
				continue
			}
			pending++
			if byAddr[common.HexToAddress(string(e.To))].text == "" {
				t.Errorf("event for an unknown address: %+v", e)
			}
			for _, sa := range silent {
				if e.To == lower(sa.addr) {
					t.Errorf("deposit to the unwatched index %d was reported", sa.index)
				}
			}
		}
		if pending != len(watched) {
			seen := map[string]int{}
			for _, e := range s.ix.snapshot() {
				if e.Status == domain.Pending {
					seen[e.TxHash+":"+string(rune('0'+e.LogIndex))]++
				}
			}
			for k, n := range seen {
				if n > 1 {
					t.Logf("DUPLICATE %s reported %d times", k, n)
				}
			}
			t.Errorf("%d pending events, want exactly one per watched account (%d)", pending, len(watched))
		}

		// All of them confirm, once, and nothing is left behind.
		s.d.mine(2)
		for _, a := range watched {
			s.ix.waitEvent("each deposit confirmed", isTx(tx[a.index], domain.Confirmed))
		}
		s.ix.waitPendingCount(0)
	})
}

// New users sign up while nora is running: an account derived now, registered now,
// and funded straight away must be picked up without a restart.
func TestRealChain_AccountCreatedWhileTheIndexerIsRunning(t *testing.T) {
	s := newScenario(t, modeWS)
	hd, _ := wallet.NewHD(devMnemonic)

	for _, idx := range []uint32{5000, 5001, 5002} {
		a := deriveAccounts(t, hd, idx)[0]
		s.ix.watch(a.text) // the "sign-up": derive, register
		rcpt := s.tk.transfer(s.payer, a.addr, usdc(float64(idx-4999)))
		ev := s.ix.waitEvent("a deposit to a brand-new account", isTx(rcpt.TxHash, domain.Pending))
		if ev.To != lower(a.addr) || ev.Amount.Int64() != usdc(float64(idx-4999)) {
			t.Errorf("index %d: %+v", idx, ev)
		}
	}
}

// A user's deposit address is reused for years. Sending to the same account
// repeatedly must produce a separate event each time, never a merge or a skip.
func TestRealChain_RepeatDepositsToOneAccountAreSeparateEvents(t *testing.T) {
	s := newScenario(t, modePoll)
	hd, _ := wallet.NewHD(devMnemonic)
	a := deriveAccounts(t, hd, 7)[0]
	s.ix.watch(a.text)

	var hashes []common.Hash
	for i := int64(1); i <= 6; i++ {
		hashes = append(hashes, s.tk.transfer(s.payer, a.addr, usdc(float64(i))).TxHash)
	}
	for i, h := range hashes {
		ev := s.ix.waitEvent("each repeat deposit", isTx(h, domain.Pending))
		if ev.Amount.Int64() != usdc(float64(i+1)) {
			t.Errorf("deposit %d: amount %s", i+1, ev.Amount)
		}
	}
	// Confirmations are 3 and these land in consecutive blocks, so the earliest are already
	// confirmed (and gone from the pending set); count lifecycle events per transaction instead.
	for i, h := range hashes {
		pending := 0
		for _, e := range s.ix.eventsFor(h) {
			if e.Status == domain.Pending {
				pending++
			}
		}
		if pending != 1 {
			t.Errorf("deposit %d was reported as pending %d times, want exactly once", i+1, pending)
		}
	}
}

func rangeIdx(from, to uint32) []uint32 {
	out := make([]uint32, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}
