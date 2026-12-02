package main

import (
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
)

func forEachMode(t *testing.T, fn func(t *testing.T, m mode)) {
	t.Helper()
	for _, m := range bothModes {
		t.Run(string(m), func(t *testing.T) { fn(t, m) })
	}
}

// A deposit to a watched address is found, reported with exactly the data the
// chain recorded, held as pending until it is deep enough, then confirmed.
func TestRealChain_DepositIsDetectedAndConfirmed(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())

		rcpt := s.tk.transfer(s.payer, s.aliceAddr(), usdc(12.5))
		ev := s.ix.waitEvent("the pending deposit", isTx(rcpt.TxHash, domain.Pending))

		// Everything in the event must match what the node actually recorded.
		if ev.Direction != domain.Incoming || ev.To != lower(s.aliceAddr()) || ev.From != lower(addrOf(s.payer)) {
			t.Errorf("parties wrong: %+v", ev)
		}
		if ev.Amount.Cmp(big.NewInt(12_500_000)) != 0 {
			t.Errorf("amount = %s, want 12500000 (12.5 USDC in base units)", ev.Amount)
		}
		if ev.BlockNum != rcpt.BlockNumber.Uint64() || ev.BlockHash != rcpt.BlockHash.Hex() || ev.BlockHash != s.d.blockHash(ev.BlockNum).Hex() {
			t.Errorf("block wrong: %d %s, receipt says %d %s", ev.BlockNum, ev.BlockHash, rcpt.BlockNumber, rcpt.BlockHash.Hex())
		}
		if ev.LogIndex != rcpt.Logs[0].Index || ev.ChainID != anvilChainID || ev.Token != domain.Address(s.tk.Addr.Hex()) {
			t.Errorf("log/chain/token wrong: %+v", ev)
		}

		stored := s.ix.pendingInStore()
		if len(stored) != 1 || stored[0].TxHash != rcpt.TxHash.Hex() || stored[0].Amount.Cmp(ev.Amount) != 0 {
			t.Fatalf("the pending event was not persisted: %+v", stored)
		}

		// Confirmations are 3: the deposit block counts as one. Two blocks on top is not
		// enough (one short); the third makes it final.
		time.Sleep(500 * time.Millisecond)
		if got := s.ix.eventsFor(rcpt.TxHash); len(got) != 1 {
			t.Fatalf("confirmed with 1 of 3 confirmations: %+v", got)
		}
		s.d.mine(1)
		time.Sleep(500 * time.Millisecond)
		if got := s.ix.eventsFor(rcpt.TxHash); len(got) != 1 {
			t.Fatalf("confirmed with 2 of 3 confirmations: %+v", got)
		}
		s.d.mine(1)
		conf := s.ix.waitEvent("the confirmed deposit", isTx(rcpt.TxHash, domain.Confirmed))
		if conf.Amount.Cmp(ev.Amount) != 0 || conf.To != ev.To || conf.BlockHash != ev.BlockHash {
			t.Errorf("confirmed event differs from the pending one: %+v vs %+v", conf, ev)
		}
		s.ix.waitPendingCount(0)

		// Shutting down flushes the cursor to Redis, past the deposit block.
		s.ix.stop()
		if got := s.ix.cursor(); got < ev.BlockNum {
			t.Errorf("persisted cursor %d is behind the deposit block %d", got, ev.BlockNum)
		}
	})
}

// Funds leaving a watched address are reported too, in the other direction.
func TestRealChain_OutgoingTransferFromAWatchedAddress(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())

		fund := s.tk.mint(s.aliceAddr(), usdc(50)) // a mint is a deposit from the zero address
		in := s.ix.waitEvent("the funding deposit", isTx(fund.TxHash, domain.Pending))
		if in.Direction != domain.Incoming || in.From != "0x0000000000000000000000000000000000000000" {
			t.Errorf("mint deposit = %+v", in)
		}

		out := s.tk.transfer(s.alice, s.bobAddr(), usdc(20))
		ev := s.ix.waitEvent("the outgoing transfer", isTx(out.TxHash, domain.Pending))
		if ev.Direction != domain.Outgoing || ev.From != lower(s.aliceAddr()) || ev.To != lower(s.bobAddr()) || ev.Amount.Cmp(big.NewInt(20_000_000)) != 0 {
			t.Errorf("outgoing = %+v", ev)
		}
	})
}

// What must NOT be reported. Each noise transfer is sent BEFORE a control deposit;
// events are processed in order, so once the control is seen the noise has been
// seen and rejected too, and only the control may exist.
func TestRealChain_IgnoresEverythingThatIsNotADepositToAWatchedAddress(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())

		s.tk.transfer(s.payer, s.bobAddr(), usdc(5)) // between two unwatched addresses
		s.tk.transfer(s.payer, s.aliceAddr(), 0)     // zero-value: the address-poisoning trick

		fake := s.d.deployToken() // identical Transfer event, but not the configured token
		fake.mint(addrOf(s.payer), usdc(100))
		fake.transfer(s.payer, s.aliceAddr(), usdc(7)) // a counterfeit "USDC" to a watched address

		control := s.tk.transfer(s.payer, s.aliceAddr(), usdc(1))
		s.ix.waitEvent("the control deposit", isTx(control.TxHash, domain.Pending))

		got := s.ix.snapshot()
		if len(got) != 1 || got[0].TxHash != control.TxHash.Hex() {
			t.Errorf("expected only the control deposit, got %d events: %+v", len(got), got)
		}
		if p := s.ix.pendingInStore(); len(p) != 1 {
			t.Errorf("pending set = %d entries, want 1", len(p))
		}
	})
}

// Users' addresses arrive in whatever case the caller had: checksummed,
// lower-case or shouting. All must match the lower-case address on chain.
func TestRealChain_WatchedAddressesMatchRegardlessOfCase(t *testing.T) {
	s := newScenario(t, modePoll)
	checksummed := s.aliceAddr()
	shouting := s.bobAddr()
	s.ix.watch(checksummed.Hex())                                                // 0xAbC... (EIP-55)
	s.ix.watch("0x" + strings.ToUpper(strings.TrimPrefix(shouting.Hex(), "0x"))) // 0xABC...

	a := s.tk.transfer(s.payer, checksummed, usdc(1))
	b := s.tk.transfer(s.payer, shouting, usdc(2))
	if ev := s.ix.waitEvent("the checksummed address deposit", isTx(a.TxHash, domain.Pending)); ev.To != lower(checksummed) {
		t.Errorf("event = %+v", ev)
	}
	if ev := s.ix.waitEvent("the upper-case address deposit", isTx(b.TxHash, domain.Pending)); ev.To != lower(shouting) {
		t.Errorf("event = %+v", ev)
	}
}

// Several transfers in one transaction are separate events, told apart by log index.
func TestRealChain_SeveralTransfersInOneTransaction(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		s := newScenario(t, m)
		s.ix.watch(s.aliceAddr().Hex())
		s.ix.watch(s.bobAddr().Hex())

		rcpt := s.tk.tx(s.payer, "batchTransfer",
			[]common.Address{s.aliceAddr(), s.bobAddr(), s.aliceAddr()},
			[]*big.Int{big.NewInt(1_000_000), big.NewInt(2_000_000), big.NewInt(3_000_000)})
		if len(rcpt.Logs) != 3 {
			t.Fatalf("expected 3 logs, got %d", len(rcpt.Logs))
		}

		want := []int64{1_000_000, 2_000_000, 3_000_000}
		wantTo := []common.Address{s.aliceAddr(), s.bobAddr(), s.aliceAddr()}
		for i, l := range rcpt.Logs {
			ev := s.ix.waitEvent("one event per log", isLog(rcpt.TxHash, l.Index, domain.Pending))
			if ev.Amount.Int64() != want[i] || ev.To != lower(wantTo[i]) {
				t.Errorf("log %d: %+v", l.Index, ev)
			}
		}
		if got := s.ix.pendingInStore(); len(got) != 3 {
			t.Errorf("pending set has %d entries; the three events must not overwrite each other", len(got))
		}

		s.d.mine(2)
		for _, l := range rcpt.Logs {
			s.ix.waitEvent("each log confirmed", isLog(rcpt.TxHash, l.Index, domain.Confirmed))
		}
		s.ix.waitPendingCount(0)
	})
}

// A deposit pulled in with approve + transferFrom (how sweeps and relayers move
// funds) reports the token OWNER as sender, not the relayer who sent the transaction.
func TestRealChain_DepositViaTransferFromNamesTheRealSender(t *testing.T) {
	s := newScenario(t, modePoll)
	s.ix.watch(s.aliceAddr().Hex())
	relayer := devKeys[4]

	s.tk.tx(s.payer, "approve", addrOf(relayer), big.NewInt(usdc(10)))
	rcpt := s.tk.tx(relayer, "transferFrom", addrOf(s.payer), s.aliceAddr(), big.NewInt(usdc(3)))

	ev := s.ix.waitEvent("the transferFrom deposit", isTx(rcpt.TxHash, domain.Pending))
	if ev.From != lower(addrOf(s.payer)) || ev.From == lower(addrOf(relayer)) || ev.Amount.Int64() != usdc(3) {
		t.Errorf("event = %+v; the sender must be the token owner, not the relayer", ev)
	}
}

// Addresses can be added and removed while the indexer is running.
func TestRealChain_WatchListChangesTakeEffectWhileRunning(t *testing.T) {
	s := newScenario(t, modeWS)

	s.ix.watch(s.aliceAddr().Hex())
	first := s.tk.transfer(s.payer, s.aliceAddr(), usdc(1))
	s.ix.waitEvent("a deposit after watching", isTx(first.TxHash, domain.Pending))

	s.ix.unwatch(s.aliceAddr().Hex())
	s.tk.transfer(s.payer, s.aliceAddr(), usdc(2)) // no longer watched

	s.ix.watch(s.bobAddr().Hex())
	control := s.tk.transfer(s.payer, s.bobAddr(), usdc(3))
	s.ix.waitEvent("the control deposit", isTx(control.TxHash, domain.Pending))

	got := s.ix.snapshot()
	if len(got) != 2 || got[0].TxHash != first.TxHash.Hex() || got[1].TxHash != control.TxHash.Hex() {
		t.Errorf("want exactly the first and the control deposit, got %+v", got)
	}
}

// Arc-style chains log USDC from a system emitter at 18 decimals while the ERC-20
// interface uses 6. Tracking the emitter must count each movement once, in 6
// decimals, and ignore the duplicate log from the token contract itself.
func TestRealChain_ArcStyleEmitterIsScaledAndCountedOnce(t *testing.T) {
	d := newDevChain(t)
	tk := d.deployToken()
	emitter := d.deploy(devKeys[0], emitterBin)
	ix := newIndexer(t, d, []domain.Token{{
		Symbol: "USDC", Address: tk.Addr.Hex(), Decimals: 6,
		EventAddress: emitter.Hex(), EventDecimals: 18,
	}}, modePoll, 50) // deep: no confirmations in this test, so each movement yields exactly one (pending) event
	ix.startAndWaitReady()

	payer, alice := devKeys[1], addrOf(devKeys[2])
	tk.mint(addrOf(payer), usdc(100))
	ix.watch(alice.Hex())

	fire := func(v *big.Int) common.Hash {
		data, err := d.emitAB.Pack("fire", addrOf(payer), alice, v)
		if err != nil {
			t.Fatal(err)
		}
		return d.send(devKeys[0], &emitter, data, false).TxHash
	}

	fire(big.NewInt(100_000_000_000))                      // 1e11 wei-USDC: under one micro-USDC, truncates to 0
	tk.transfer(payer, alice, usdc(4))                     // the ERC-20's own log: must not be counted
	half := fire(big.NewInt(2_500_000_000_000_000_000))    // 2.5 USDC at 18 decimals
	control := fire(big.NewInt(1_000_000_000_000_000_000)) // 1 USDC at 18 decimals

	got := ix.waitEvent("the 2.5 USDC emitter log", isTx(half, domain.Pending))
	if got.Amount.Cmp(big.NewInt(2_500_000)) != 0 || got.Token != domain.Address(tk.Addr.Hex()) {
		t.Errorf("event = %+v; want 2500000 base units attributed to the ERC-20 token", got)
	}
	ix.waitEvent("the control", isTx(control, domain.Pending))
	if all := ix.snapshot(); len(all) != 2 {
		t.Errorf("want exactly 2 events (the dust log and the ERC-20 log must be ignored), got %+v", all)
	}
}

// Deposit addresses come from the HD wallet. The derived address must be a real
// address the derived key controls, the indexer must find deposits to it, and it
// must also see the funds leave when that key signs a transfer.
func TestRealChain_HDDerivedAddressEndToEnd(t *testing.T) {
	s := newScenario(t, modePoll)

	hd, err := wallet.NewHD("test test test test test test test test test test test junk")
	if err != nil {
		t.Fatal(err)
	}
	w0, err := hd.Derive(0, domain.EVM)
	if err != nil {
		t.Fatal(err)
	}
	w1, err := hd.Derive(1, domain.EVM)
	if err != nil {
		t.Fatal(err)
	}
	key0, err := crypto.HexToECDSA(string(w0.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	addr0, addr1 := common.HexToAddress(string(w0.Address)), common.HexToAddress(string(w1.Address))
	if crypto.PubkeyToAddress(key0.PublicKey) != addr0 {
		t.Fatalf("the derived private key does not control the derived address %s", addr0)
	}
	if addr0 == addr1 {
		t.Fatal("two derivation indexes produced the same address")
	}

	s.ix.watch(string(w0.Address)) // exactly what a user-facing flow would register

	s.tk.transfer(s.payer, addr1, usdc(9)) // sibling address, not watched: must be ignored
	dep := s.tk.transfer(s.payer, addr0, usdc(25))
	ev := s.ix.waitEvent("the deposit to the derived address", isTx(dep.TxHash, domain.Pending))
	if ev.To != lower(addr0) || ev.Amount.Int64() != usdc(25) {
		t.Errorf("deposit = %+v", ev)
	}
	if n := len(s.ix.snapshot()); n != 1 {
		t.Errorf("the sibling address's deposit leaked through: %d events", n)
	}

	// Sweep it out with the derived key: gas first (a deposit address holds no ETH).
	s.d.setBalance(addr0, big.NewInt(1e18))
	sweep := s.tk.transfer(key0, s.bobAddr(), usdc(25))
	out := s.ix.waitEvent("the sweep leaving the derived address", isTx(sweep.TxHash, domain.Pending))
	if out.Direction != domain.Outgoing || out.From != lower(addr0) || out.To != lower(s.bobAddr()) {
		t.Errorf("sweep = %+v", out)
	}
	if bal := s.tk.balanceOf(addr0); bal.Sign() != 0 {
		t.Errorf("derived address still holds %s after the sweep", bal)
	}
}
