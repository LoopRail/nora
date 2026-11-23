package domain

import (
	"math/big"
	"testing"
)

// Circle's published USDC issuers (valid strkeys).
const (
	usdcIssuerMainnet = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"
	usdcIssuerTestnet = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
)

func mustDecodeAccount(t *testing.T, g string) []byte {
	t.Helper()
	_, p, ok := decodeStrkey(g)
	if !ok {
		t.Fatalf("%s is not a valid strkey", g)
	}
	return p
}

func TestIsStellarAccount(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{usdcIssuerMainnet, true},
		{usdcIssuerTestnet, true},
		{"", false},
		{usdcIssuerMainnet[:55], false},                         // truncated
		{usdcIssuerMainnet[:55] + "A", false},                   // bad checksum
		{"g" + usdcIssuerMainnet[1:], false},                    // lower case
		{"0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", false},   // EVM
		{"EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v", false}, // Solana
	}
	for _, tt := range tests {
		if got := IsStellarAccount(tt.in); got != tt.want {
			t.Errorf("IsStellarAccount(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestStellarMuxedRoundTrip(t *testing.T) {
	pub := mustDecodeAccount(t, usdcIssuerTestnet)
	m := EncodeStellarMuxed(pub, 9007199254740993) // > 2^53, must survive intact

	if !IsStellarMuxed(m) || IsStellarAccount(m) {
		t.Fatalf("muxed address misclassified: %s", m)
	}
	if m[0] != 'M' || len(m) != 69 {
		t.Errorf("muxed = %q (len %d), want M... of 69 chars", m, len(m))
	}
	acct, id, ok := SplitStellarMuxed(m)
	if !ok || acct != usdcIssuerTestnet || id != 9007199254740993 {
		t.Errorf("SplitStellarMuxed = %q, %d, %v", acct, id, ok)
	}
	if _, _, ok := SplitStellarMuxed(usdcIssuerTestnet); ok {
		t.Error("plain account must not split as muxed")
	}
}

func TestEncodeStellarAccountMatchesKnownAddress(t *testing.T) {
	if got := EncodeStellarAccount(mustDecodeAccount(t, usdcIssuerMainnet)); got != usdcIssuerMainnet {
		t.Errorf("round trip = %q", got)
	}
}

func TestTokenEmitterDefaults(t *testing.T) {
	tok := Token{Address: "0xabc", Decimals: 6}
	if tok.EmitterAddress() != "0xabc" || tok.EmitterDecimals() != 6 {
		t.Errorf("defaults wrong: %s %d", tok.EmitterAddress(), tok.EmitterDecimals())
	}
	tok.EventAddress, tok.EventDecimals = "0xdef", 18
	if tok.EmitterAddress() != "0xdef" || tok.EmitterDecimals() != 18 {
		t.Errorf("overrides ignored: %s %d", tok.EmitterAddress(), tok.EmitterDecimals())
	}
}

func TestTokenScaleEventAmount(t *testing.T) {
	arc := Token{Decimals: 6, EventDecimals: 18}
	if got := arc.ScaleEventAmount(big.NewInt(1_500_000_000_000_000_000)); got.Int64() != 1_500_000 {
		t.Errorf("1.5 USDC at 18 decimals -> %s, want 1500000", got)
	}
	if got := arc.ScaleEventAmount(big.NewInt(999_999_999_999)); got.Sign() != 0 {
		t.Errorf("sub-micro dust should truncate to 0, got %s", got)
	}

	same := Token{Decimals: 6}
	if got := same.ScaleEventAmount(big.NewInt(42)); got.Int64() != 42 {
		t.Errorf("unscaled amount changed: %s", got)
	}

	up := Token{Decimals: 18, EventDecimals: 6}
	if got := up.ScaleEventAmount(big.NewInt(3)); got.String() != "3000000000000" {
		t.Errorf("scale up = %s", got)
	}

	// The input must never be mutated.
	in := big.NewInt(1_000_000_000_000)
	arc.ScaleEventAmount(in)
	if in.Int64() != 1_000_000_000_000 {
		t.Error("ScaleEventAmount mutated its argument")
	}
}
