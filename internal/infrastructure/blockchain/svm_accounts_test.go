package blockchain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/LoopRail/nora/internal/domain"
)

// Solana deposit wallets derived by wallet.HD from the dev mnemonic, by account
// index. They are pinned in internal/infrastructure/wallet (TestHDDerivation_Pinned...),
// so if the derivation ever changes both places fail together.
var derivedSolana = []struct {
	index uint32
	owner string
}{
	{0, "F8KHS8tjS645zd7zTYo5pKLGWBrgcHBFpNS34AFLdRjq"},
	{1, "8as6kNHXYR8DCb4bPvr733Lz4o5PcAkLXs3cgeKZXcjz"},
	{2, "WJASWquTwd7gboPYnKGs8u536XQ4ot8kC4Yyo4zeFJF"},
	{1000, "8mNATtbs1iRFqQAnufWR52RLcDDN7jCgGuVRgx2E5CrV"},
	{2147483647, "2WwrsFK89RsBrq9Ux8TCAqXcta9FwC8taa5nMpRoXYjj"},
}

// Deposits arrive at a wallet's USDC token account, not at the wallet. For each
// derived wallet the indexer must work out its token account, find the deposit
// there and credit the wallet, and credit nobody else.
func TestSVMPoll_DepositsToIndexDerivedWallets(t *testing.T) {
	old := sigFetchDelay
	sigFetchDelay = 0
	defer func() { sigFetchDelay = old }()

	mint := solana.MustPublicKeyFromBase58(usdcMint)
	type acct struct {
		index   uint32
		owner   string
		ata     solana.PublicKey
		sig     solana.Signature
		amount  string
		watched bool
	}
	var accts []acct
	for i, d := range derivedSolana {
		ata, err := getAssociatedTokenAddress(mint, solana.MustPublicKeyFromBase58(d.owner))
		if err != nil {
			t.Fatal(err)
		}
		// Index 2 is derived but nobody registered it: its funds must be ignored.
		accts = append(accts, acct{d.index, d.owner, ata, testSig(byte(10 + i)), []string{"1100000", "2200000", "3300000", "4400000", "5500000"}[i], d.index != 2})
	}

	mock := newMockSolana(t)
	mock.handle("getSlot", func([]json.RawMessage) (any, error) { return 1000, nil })
	mock.handle("getSignaturesForAddress", func(params []json.RawMessage) (any, error) {
		var account string
		_ = json.Unmarshal(params[0], &account)
		for _, a := range accts {
			if a.ata.String() == account {
				return []map[string]any{sigEntry(a.sig, 950, "confirmed")}, nil
			}
		}
		return []map[string]any{}, nil
	})
	mock.handle("getTransaction", func(params []json.RawMessage) (any, error) {
		var sig string
		_ = json.Unmarshal(params[0], &sig)
		for _, a := range accts {
			if a.sig.String() == sig {
				return depositTxAmount(950, a.ata.String(), a.amount), nil
			}
		}
		return nil, nil
	})

	var watched []string
	for _, a := range accts {
		if a.watched {
			watched = append(watched, a.owner)
		}
	}
	pub, store := &fakePub{}, &fakeStore{}
	chain := domain.Chain{
		ChainID: 800000001, Name: "solana-accounts", NetworkType: domain.SVM,
		RPC:    domain.RPC{HTTP: mock.srv.URL},
		Tokens: []domain.Token{{Symbol: "USDC", Address: usdcMint, Decimals: 6}},
	}
	l := NewSVMListener(chain, &fakeRegistry{list: watched}, pub, store, nil)
	l.setLastSlot(900)

	if _, err := l.poll(context.Background(), rpc.New(mock.srv.URL)); err != nil {
		t.Fatal(err)
	}

	got := map[string]domain.TransferEvent{}
	for _, e := range pub.events {
		if _, dup := got[string(e.To)]; dup {
			t.Errorf("wallet %s was credited twice", e.To)
		}
		got[string(e.To)] = e
	}
	for _, a := range accts {
		ev, credited := got[a.owner]
		switch {
		case a.watched && !credited:
			t.Errorf("index %d (%s): deposit not found", a.index, a.owner)
		case a.watched && (ev.Amount.String() != a.amount || ev.Direction != domain.Incoming || ev.TxHash != a.sig.String()):
			t.Errorf("index %d: %+v, want amount %s from %s", a.index, ev, a.amount, a.sig)
		case !a.watched && credited:
			t.Errorf("index %d was not watched but was credited: %+v", a.index, ev)
		}
	}
	if len(pub.events) != len(watched) {
		t.Errorf("%d events, want %d (one per watched wallet)", len(pub.events), len(watched))
	}
}

// A single transaction paying a watched wallet and an unwatched one: only the
// watched wallet may be credited, with its own amount.
func TestParseTransfers_OneTransactionPayingWatchedAndUnwatchedWallets(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	ataOf := func(owner string) solana.PublicKey {
		a, err := getAssociatedTokenAddress(mint, solana.MustPublicKeyFromBase58(owner))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	watchedATA, otherATA := ataOf(derivedSolana[0].owner), ataOf(derivedSolana[2].owner)

	tx := parsedTx([]*rpc.ParsedInstruction{
		tokenIx(t, "transferChecked", map[string]any{"source": "Payer", "destination": watchedATA.String(), "authority": "PayerWallet", "mint": usdcMint, "tokenAmount": map[string]any{"amount": "7000000"}}),
		tokenIx(t, "transferChecked", map[string]any{"source": "Payer", "destination": otherATA.String(), "authority": "PayerWallet", "mint": usdcMint, "tokenAmount": map[string]any{"amount": "9000000"}}),
	}, nil)

	evs := parseTransfers(tx, mint, map[string]string{watchedATA.String(): derivedSolana[0].owner}, 1, "sig", 5, domain.Pending)
	if len(evs) != 1 || string(evs[0].To) != derivedSolana[0].owner || evs[0].Amount.Int64() != 7_000_000 {
		t.Errorf("events = %+v; only the watched wallet's own 7 USDC may be credited", evs)
	}
}

// Each wallet has exactly one token account, and no two wallets share one.
func TestDerivedSolanaWalletsHaveDistinctTokenAccounts(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58(usdcMint)
	seen := map[string]uint32{}
	for _, d := range derivedSolana {
		ata, err := getAssociatedTokenAddress(mint, solana.MustPublicKeyFromBase58(d.owner))
		if err != nil {
			t.Fatal(err)
		}
		if ata.String() == d.owner {
			t.Errorf("index %d: the token account equals the wallet", d.index)
		}
		if other, dup := seen[ata.String()]; dup {
			t.Errorf("indexes %d and %d share a token account", other, d.index)
		}
		seen[ata.String()] = d.index
	}
}
