package main

import (
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
)

// Deposits that land while the indexer is down are found on restart, from the
// cursor it saved at shutdown, and nothing it already reported is reported again.
func TestRealChain_RestartCatchesUpOnMissedDeposits(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())

		before := s.tk.transfer(s.payer, s.aliceAddr(), usdc(1))
		s.ix.waitEvent("the deposit before the shutdown", isTx(before.TxHash, domain.Pending))
		s.ix.stop() // graceful: persists the cursor

		// While nora is down: two deposits with a stretch of empty blocks between them.
		missed1 := s.tk.transfer(s.payer, s.aliceAddr(), usdc(2))
		s.d.mine(25)
		missed2 := s.tk.transfer(s.payer, s.aliceAddr(), usdc(3))

		s.ix.start()
		s.ix.waitEvent("the first missed deposit", isTx(missed1.TxHash, domain.Pending))
		s.ix.waitEvent("the second missed deposit", isTx(missed2.TxHash, domain.Pending))

		// Give a re-read of old blocks every chance to happen, then check nothing is doubled.
		time.Sleep(600 * time.Millisecond)
		for _, tx := range []struct {
			name string
			hash string
		}{{"before", before.TxHash.Hex()}, {"missed1", missed1.TxHash.Hex()}, {"missed2", missed2.TxHash.Hex()}} {
			pending := 0
			for _, e := range s.ix.snapshot() {
				if e.TxHash == tx.hash && e.Status == domain.Pending {
					pending++
				}
			}
			if pending != 1 {
				t.Errorf("%s deposit was reported as pending %d times, want exactly once", tx.name, pending)
			}
		}
	})
}

// A first start has no cursor. It begins at the chain head: history is NOT replayed
// (a mainnet backfill from genesis would never finish), only new deposits count.
func TestRealChain_FreshStartDoesNotReplayHistory(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		d := newDevChain(t)
		tk := d.deployToken()
		ix := newIndexer(t, d, usdcToken(tk.Addr), m, 3)
		payer, alice := devKeys[1], addrOf(devKeys[2])

		tk.mint(addrOf(payer), usdc(100))
		ix.watch(alice.Hex())
		old := tk.transfer(payer, alice, usdc(5)) // a deposit that happened long before nora existed

		ix.startAndWaitReady()
		fresh := tk.transfer(payer, alice, usdc(6))
		ix.waitEvent("a deposit made after the start", isTx(fresh.TxHash, domain.Pending))

		if got := ix.eventsFor(old.TxHash); len(got) != 0 {
			t.Errorf("history was replayed: %+v", got)
		}
	})
}

// A long outage means a gap of thousands of blocks, far beyond what one eth_getLogs
// call may cover. The scan must be chunked and still find deposits at both ends.
func TestRealChain_FindsDepositsAcrossAGapOfThousandsOfBlocks(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())
		s.ix.stop()

		first := s.tk.transfer(s.payer, s.aliceAddr(), usdc(1))
		s.d.mine(4500)
		last := s.tk.transfer(s.payer, s.aliceAddr(), usdc(2))
		head := s.d.head()
		if head-first.BlockNumber.Uint64() < 4500 {
			t.Fatalf("gap is only %d blocks", head-first.BlockNumber.Uint64())
		}

		s.ix.start()
		s.ix.waitEvent("the deposit at the start of the gap", isTx(first.TxHash, domain.Pending))
		s.ix.waitEvent("the deposit at the end of the gap", isTx(last.TxHash, domain.Pending))

		s.ix.stop()
		if got := s.ix.cursor(); got < head {
			t.Errorf("cursor %d did not reach the head %d", got, head)
		}
	})
}

// A re-org: the chain replaces the block the deposit was in. The indexer already
// reported the deposit as pending, but it must NEVER confirm it (that would credit
// money that no longer exists), it must clear it, and it must keep working.
func TestRealChain_ReorgedDepositIsDroppedAndNeverConfirmed(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())

		var snapshot string
		s.d.call(&snapshot, "evm_snapshot")

		doomed := s.tk.transfer(s.payer, s.aliceAddr(), usdc(10))
		pending := s.ix.waitEvent("the deposit that will be re-orged", isTx(doomed.TxHash, domain.Pending))
		s.ix.waitPendingCount(1)

		// The chain forgets the block (and the deposit) and grows a different one in its place.
		var reverted bool
		s.d.call(&reverted, "evm_revert", snapshot)
		if !reverted {
			t.Fatal("anvil refused to revert")
		}
		s.d.call(nil, "evm_increaseTime", 30)
		s.d.mine(6)
		if s.d.blockHash(pending.BlockNum) == doomed.BlockHash {
			t.Fatal("the test did not actually re-org the block")
		}
		if bal := s.tk.balanceOf(s.aliceAddr()); bal.Sign() != 0 {
			t.Fatalf("the deposit still exists on chain (balance %s)", bal)
		}

		s.ix.waitPendingCount(0) // dropped, not confirmed
		time.Sleep(500 * time.Millisecond)
		for _, e := range s.ix.eventsFor(doomed.TxHash) {
			if e.Status == domain.Confirmed {
				t.Fatalf("a re-orged deposit was confirmed: %+v", e)
			}
		}

		// And the indexer is still healthy: a real deposit after the re-org goes through.
		real := s.tk.transfer(s.payer, s.aliceAddr(), usdc(4))
		s.ix.waitEvent("a deposit after the re-org", isTx(real.TxHash, domain.Pending))
		s.d.mine(2)
		s.ix.waitEvent("the deposit after the re-org, confirmed", isTx(real.TxHash, domain.Confirmed))
	})
}

// Providers' WebSocket endpoints go down, or never worked (Base's and Arbitrum's
// public RPCs do not serve JSON-RPC WebSockets at all). The HTTP endpoint is
// enough to find every deposit, so the indexer must keep indexing by polling
// while it retries the WebSocket, instead of sitting idle.
func TestRealChain_DepositsAreFoundWhileTheWebSocketIsDown(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	ix := newIndexer(t, d, usdcToken(tk.Addr), modeWS, 3)
	ix.chain.RPC.WSS = "ws://127.0.0.1:1" // nothing listens here: the WebSocket is down

	payer, alice := devKeys[1], addrOf(devKeys[2])
	tk.mint(addrOf(payer), usdc(100))
	ix.watch(alice.Hex())
	ix.startAndWaitReady()

	rcpt := tk.transfer(payer, alice, usdc(8))
	ev := ix.waitEvent("a deposit found by polling while the WebSocket is down", isTx(rcpt.TxHash, domain.Pending))
	if ev.To != lower(alice) || ev.Amount.Int64() != usdc(8) {
		t.Errorf("event = %+v", ev)
	}
	d.mine(2)
	ix.waitEvent("and confirmed", isTx(rcpt.TxHash, domain.Confirmed))
}
