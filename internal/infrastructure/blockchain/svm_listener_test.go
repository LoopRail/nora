package blockchain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

func TestParseTokenAmount_TokenAmountString(t *testing.T) {
	info := map[string]any{
		"tokenAmount": map[string]any{
			"amount": "1000000",
		},
	}
	got := parseTokenAmount(info)
	if got != 1000000 {
		t.Errorf("got %d, want 1000000", got)
	}
}

func TestParseTokenAmount_TokenAmountFloat(t *testing.T) {
	info := map[string]any{
		"tokenAmount": map[string]any{
			"uiAmount": float64(42.5),
		},
	}
	got := parseTokenAmount(info)
	if got != 42 {
		t.Errorf("got %d, want 42", got)
	}
}

func TestParseTokenAmount_TopLevelAmount(t *testing.T) {
	info := map[string]any{
		"amount": "5000000",
	}
	got := parseTokenAmount(info)
	if got != 5000000 {
		t.Errorf("got %d, want 5000000", got)
	}
}

func TestParseTokenAmount_Empty(t *testing.T) {
	info := map[string]any{}
	got := parseTokenAmount(info)
	if got != 0 {
		t.Errorf("got %d, want 0", got)
	}
}

func TestParseTokenAmount_NilTokenAmount(t *testing.T) {
	info := map[string]any{
		"tokenAmount": nil,
		"amount":      "999",
	}
	got := parseTokenAmount(info)
	if got != 999 {
		t.Errorf("got %d, want 999", got)
	}
}

func TestGetAssociatedTokenAddress_Deterministic(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner := solana.MustPublicKeyFromBase58("7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")

	addr1, _ := getAssociatedTokenAddress(mint, owner)
	addr2, _ := getAssociatedTokenAddress(mint, owner)

	if addr1 != addr2 {
		t.Errorf("ATA not deterministic: %s != %s", addr1, addr2)
	}
}

func TestGetAssociatedTokenAddress_DifferentOwners(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner1 := solana.MustPublicKeyFromBase58("7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")
	owner2 := solana.MustPublicKeyFromBase58("GVX4CBNn7fESBp2mUNk3TnDGPiD7S6wJqPbQMwp8CzK9")

	addr1, _ := getAssociatedTokenAddress(mint, owner1)
	addr2, _ := getAssociatedTokenAddress(mint, owner2)

	if addr1 == addr2 {
		t.Errorf("different owners should produce different ATAs: %s", addr1)
	}
}

func TestGetAssociatedTokenAddress_KnownUSDC(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner := solana.MustPublicKeyFromBase58("11111111111111111111111111111111")

	addr, err := getAssociatedTokenAddress(mint, owner)
	if err != nil {
		t.Fatal(err)
	}

	if addr == (solana.PublicKey{}) {
		t.Error("ATA should not be zero key")
	}

	if len(addr) != 32 {
		t.Errorf("ATA should be 32 bytes, got %d", len(addr))
	}
}

// The canonical ATA of this wallet/mint pair (derived with the SPL
// associated-token program) must match what we compute.
func TestGetAssociatedTokenAddress_Canonical(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner := solana.MustPublicKeyFromBase58("7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")

	want, _, err := solana.FindProgramAddress(
		[][]byte{owner.Bytes(), solana.TokenProgramID.Bytes(), mint.Bytes()},
		solana.SPLAssociatedTokenAccountProgramID,
	)
	if err != nil {
		t.Fatal(err)
	}
	got, err := getAssociatedTokenAddress(mint, owner)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func tokenIx(t *testing.T, typ string, info map[string]any) *rpc.ParsedInstruction {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"type": typ, "info": info})
	if err != nil {
		t.Fatal(err)
	}
	var env rpc.InstructionInfoEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	return &rpc.ParsedInstruction{ProgramId: solana.TokenProgramID, Parsed: &env}
}

func parsedTx(top, inner []*rpc.ParsedInstruction) *rpc.GetParsedTransactionResult {
	return &rpc.GetParsedTransactionResult{
		Transaction: &rpc.ParsedTransaction{Message: rpc.ParsedMessage{Instructions: top}},
		Meta: &rpc.ParsedTransactionMeta{
			InnerInstructions: []rpc.ParsedInnerInstruction{{Instructions: inner}},
		},
	}
}

func TestParseTransfers_IncomingMatchesWatchedATA(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	atas := map[string]string{"WatchedATA": "OwnerWallet"}

	tx := parsedTx([]*rpc.ParsedInstruction{
		tokenIx(t, "transferChecked", map[string]any{
			"source": "SenderATA", "destination": "WatchedATA", "authority": "SenderWallet",
			"mint": mint.String(), "tokenAmount": map[string]any{"amount": "2500000"},
		}),
	}, nil)

	evs := parseTransfers(tx, mint, atas, 1, "sig", 99, domain.Pending)
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Direction != domain.Incoming || ev.To != "OwnerWallet" || ev.From != "SenderWallet" || ev.Amount.Int64() != 2500000 {
		t.Errorf("unexpected event: %+v", ev)
	}
}

func TestParseTransfers_InnerInstructionsAndLogIndex(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	atas := map[string]string{"A": "OwnerA", "B": "OwnerB"}

	tx := parsedTx(
		[]*rpc.ParsedInstruction{tokenIx(t, "transfer", map[string]any{"source": "X", "destination": "A", "amount": "1"})},
		[]*rpc.ParsedInstruction{tokenIx(t, "transfer", map[string]any{"source": "B", "destination": "Y", "amount": "2"})},
	)

	evs := parseTransfers(tx, mint, atas, 1, "sig", 1, domain.Pending)
	if len(evs) != 2 {
		t.Fatalf("got %d events, want 2", len(evs))
	}
	if evs[0].LogIndex != 0 || evs[1].LogIndex != 1 {
		t.Errorf("log indexes: %d, %d", evs[0].LogIndex, evs[1].LogIndex)
	}
	if evs[1].Direction != domain.Outgoing || evs[1].From != "OwnerB" {
		t.Errorf("unexpected outgoing event: %+v", evs[1])
	}
}

func TestParseTransfers_IgnoresOtherMintAndUnwatched(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	atas := map[string]string{"A": "OwnerA"}

	tx := parsedTx([]*rpc.ParsedInstruction{
		tokenIx(t, "transferChecked", map[string]any{
			"source": "X", "destination": "A", "mint": "SomeOtherMint",
			"tokenAmount": map[string]any{"amount": "5"},
		}),
		tokenIx(t, "transfer", map[string]any{"source": "X", "destination": "Z", "amount": "5"}),
	}, nil)

	if evs := parseTransfers(tx, mint, atas, 1, "sig", 1, domain.Pending); len(evs) != 0 {
		t.Errorf("got %d events, want 0", len(evs))
	}
}

func newTestSVM() *SVMListener {
	return NewSVMListener(config.ChainConfig{ChainID: 2, Name: "sol"}, &fakeRegistry{}, &fakePub{}, &fakeStore{}, nil, false)
}

func TestSVMSeenSigs_Bounded(t *testing.T) {
	s := newTestSVM()
	for i := 0; i < maxSeenSigs+5; i++ {
		s.markSeen(string(rune('a'+i%26)) + string(rune(i)))
	}
	s.mu.Lock()
	n := len(s.seenSigs)
	s.mu.Unlock()
	if n > maxSeenSigs {
		t.Errorf("seenSigs grew to %d, cap %d", n, maxSeenSigs)
	}
}

func TestSVMRetry_RecordAndClear(t *testing.T) {
	s := newTestSVM()
	sig := solana.Signature{1}
	s.recordFailure(sig, 7)
	s.recordFailure(sig, 7) // idempotent

	s.mu.Lock()
	n := len(s.retry)
	s.mu.Unlock()
	if n != 1 {
		t.Fatalf("retry entries = %d, want 1", n)
	}
	s.clearRetry(sig)
	s.mu.Lock()
	n = len(s.retry)
	s.mu.Unlock()
	if n != 0 {
		t.Errorf("retry entries = %d after clear", n)
	}
}

func TestSVMFlushIfDirty_WorksAfterCancel(t *testing.T) {
	s := newTestSVM()
	s.setLastSlot(123)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.flushIfDirty(ctx)

	if got := s.store.(*fakeStore).saved; got != 123 {
		t.Errorf("saved = %d, want 123", got)
	}
}
