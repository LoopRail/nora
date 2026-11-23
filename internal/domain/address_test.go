package domain

import (
	"testing"
)

func TestAddress_Type_EVM(t *testing.T) {
	addr := Address("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266")
	if addr.Type() != EVM {
		t.Errorf("expected EVM, got %s", addr.Type())
	}
}

func TestAddress_Type_SVM(t *testing.T) {
	addr := Address("7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932")
	if addr.Type() != SVM {
		t.Errorf("expected SVM, got %s", addr.Type())
	}
}

func TestAddress_Type_Empty(t *testing.T) {
	addr := Address("")
	if addr.Type() != EVM {
		t.Errorf("expected EVM for empty, got %s", addr.Type())
	}
}

func TestAddress_Type_Other(t *testing.T) {
	addr := Address("0xshort")
	if addr.Type() != EVM {
		t.Errorf("expected EVM fallback, got %s", addr.Type())
	}
}

func TestAddress_Type_SVM_AnyFirstCharacterAndLength(t *testing.T) {
	// Base58 addresses can start with any character and be 32-44 chars long.
	for _, a := range []string{
		"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v",
		"4zMMC9srt5Ri5X14GAgXhaHii3GnPAEERYPJgZJDncDU",
		"11111111111111111111111111111111", // system program, 32 chars
	} {
		if got := Address(a).Type(); got != SVM {
			t.Errorf("%s: got %s, want svm", a, got)
		}
	}
}

func TestAddress_Type_Stellar(t *testing.T) {
	for _, a := range []string{usdcIssuerMainnet, usdcIssuerTestnet} {
		if got := Address(a).Type(); got != Stellar {
			t.Errorf("%s: got %s, want stellar", a, got)
		}
	}
	muxed := EncodeStellarMuxed(mustDecodeAccount(t, usdcIssuerMainnet), 42)
	if got := Address(muxed).Type(); got != Stellar {
		t.Errorf("muxed: got %s, want stellar", got)
	}
}

func TestAddress_Type_RejectsCorruptedStellar(t *testing.T) {
	bad := usdcIssuerMainnet[:55] + "A" // checksum no longer matches
	if got := Address(bad).Type(); got == Stellar {
		t.Error("address with a bad checksum was accepted as Stellar")
	}
}
