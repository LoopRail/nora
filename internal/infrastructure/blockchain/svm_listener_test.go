package blockchain

import (
	"testing"

	"github.com/gagliardetto/solana-go"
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

	addr1 := getAssociatedTokenAddress(mint, owner)
	addr2 := getAssociatedTokenAddress(mint, owner)

	if addr1 != addr2 {
		t.Errorf("ATA not deterministic: %s != %s", addr1, addr2)
	}
}

func TestGetAssociatedTokenAddress_DifferentOwners(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner1 := solana.MustPublicKeyFromBase58("7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")
	owner2 := solana.MustPublicKeyFromBase58("GVX4CBNn7fESBp2mUNk3TnDGPiD7S6wJqPbQMwp8CzK9")

	addr1 := getAssociatedTokenAddress(mint, owner1)
	addr2 := getAssociatedTokenAddress(mint, owner2)

	if addr1 == addr2 {
		t.Errorf("different owners should produce different ATAs: %s", addr1)
	}
}

func TestGetAssociatedTokenAddress_KnownUSDC(t *testing.T) {
	mint := solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	owner := solana.MustPublicKeyFromBase58("11111111111111111111111111111111")

	addr := getAssociatedTokenAddress(mint, owner)

	if addr == (solana.PublicKey{}) {
		t.Error("ATA should not be zero key")
	}

	if len(addr) != 32 {
		t.Errorf("ATA should be 32 bytes, got %d", len(addr))
	}
}
