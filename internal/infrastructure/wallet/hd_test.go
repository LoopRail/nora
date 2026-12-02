package wallet

import (
	"errors"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/btcsuite/btcutil/hdkeychain"
)

func TestDerivationPath_EVM(t *testing.T) {
	path := derivationPath(0, domain.EVM)

	if len(path) != 5 {
		t.Fatalf("expected 5 segments, got %d", len(path))
	}

	if path[0] != purpose {
		t.Errorf("purpose: got %d, want %d", path[0], purpose)
	}
	if path[1] != uint32(coinTypeEVM) {
		t.Errorf("coin type: got %d, want %d", path[1], coinTypeEVM)
	}
	if path[2] != account {
		t.Errorf("account: got %d, want %d", path[2], account)
	}
	if path[3] != change {
		t.Errorf("change: got %d, want %d", path[3], change)
	}
	if path[4] != 0 {
		t.Errorf("index: got %d, want 0", path[4])
	}
}

func TestDerivationPath_SVM(t *testing.T) {
	path := derivationPath(5, domain.SVM)

	if len(path) != 5 {
		t.Fatalf("expected 5 segments, got %d", len(path))
	}

	if path[1] != uint32(coinTypeSolana) {
		t.Errorf("coin type: got %d, want %d", path[1], coinTypeSolana)
	}
	if path[4] != hdkeychain.HardenedKeyStart+5 {
		t.Errorf("index should be hardened: got %d, want %d", path[4], hdkeychain.HardenedKeyStart+5)
	}
}

func TestCoinType_EVM(t *testing.T) {
	ct := CoinType(domain.EVM)
	if ct != 60 {
		t.Errorf("got %d, want 60", ct)
	}
}

func TestCoinType_SVM(t *testing.T) {
	ct := CoinType(domain.SVM)
	if ct != 501 {
		t.Errorf("got %d, want 501", ct)
	}
}

func TestHD_DeriveEVM(t *testing.T) {
	mnemonic := "test test test test test test test test test test test junk"
	hd, err := NewHD(mnemonic)
	if err != nil {
		t.Fatalf("NewHD failed: %v", err)
	}

	w, err := hd.Derive(0, domain.EVM)
	if err != nil {
		t.Fatalf("Derive EVM failed: %v", err)
	}

	if w.Index != 0 {
		t.Errorf("index: got %d, want 0", w.Index)
	}
	if len(w.Address) != 42 {
		t.Errorf("EVM address length: got %d, want 42", len(w.Address))
	}
	if w.Address[:2] != "0x" {
		t.Errorf("EVM address prefix: got %s, want 0x", w.Address[:2])
	}
}

func TestHD_DeriveSVM(t *testing.T) {
	mnemonic := "test test test test test test test test test test test junk"
	hd, err := NewHD(mnemonic)
	if err != nil {
		t.Fatalf("NewHD failed: %v", err)
	}

	w, err := hd.Derive(0, domain.SVM)
	if err != nil {
		t.Fatalf("Derive SVM failed: %v", err)
	}

	if w.Index != 0 {
		t.Errorf("index: got %d, want 0", w.Index)
	}
	if len(w.Address) != 44 {
		t.Errorf("SVM address length: got %d, want 44", len(w.Address))
	}
}

func TestHD_DeriveDeterministic(t *testing.T) {
	mnemonic := "test test test test test test test test test test test junk"
	hd, _ := NewHD(mnemonic)

	w1, _ := hd.Derive(0, domain.EVM)
	w2, _ := hd.Derive(0, domain.EVM)

	if w1.Address != w2.Address {
		t.Errorf("derivation not deterministic: %s != %s", w1.Address, w2.Address)
	}
}

func TestHD_DeriveDifferentIndices(t *testing.T) {
	mnemonic := "test test test test test test test test test test test junk"
	hd, _ := NewHD(mnemonic)

	w0, _ := hd.Derive(0, domain.EVM)
	w1, _ := hd.Derive(1, domain.EVM)

	if w0.Address == w1.Address {
		t.Error("different indices should produce different addresses")
	}
}

func TestHD_InvalidMnemonic(t *testing.T) {
	_, err := NewHD("invalid mnemonic phrase that does not work")
	if err == nil {
		t.Error("expected error for invalid mnemonic")
	}
}

func TestHD_DeriveUnsupported(t *testing.T) {
	mnemonic := "test test test test test test test test test test test junk"
	hd, _ := NewHD(mnemonic)

	_, err := hd.Derive(0, domain.NetworkType("unknown"))
	if err == nil {
		t.Error("expected error for unsupported network type")
	}
}

func TestDerive_RejectsIndexesOutsideTheBIP44Range(t *testing.T) {
	hd, err := NewHD("test test test test test test test test test test test junk")
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range []domain.NetworkType{domain.EVM, domain.SVM} {
		for _, idx := range []uint32{MaxIndex + 1, MaxIndex + 2, 1 << 31, 1<<32 - 1} {
			if w, err := hd.Derive(idx, network); !errors.Is(err, ErrIndexOutOfRange) || w != nil {
				t.Errorf("%s index %d: got %v, %v; want ErrIndexOutOfRange (it would be out of spec)", network, idx, w, err)
			}
		}
		for _, idx := range []uint32{0, 1, MaxIndex - 1, MaxIndex} {
			if w, err := hd.Derive(idx, network); err != nil || w == nil {
				t.Errorf("%s index %d must be derivable: %v", network, idx, err)
			}
		}
	}
}

func TestDerive_EveryIndexIsDeterministicAndUnique(t *testing.T) {
	hd, _ := NewHD("test test test test test test test test test test test junk")
	for _, network := range []domain.NetworkType{domain.EVM, domain.SVM} {
		seen := map[domain.Address]uint32{}
		for _, idx := range append(rangeU32(0, 300), 1000, 65535, 1_000_000, MaxIndex) {
			a, err := hd.Derive(idx, network)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := hd.Derive(idx, network)
			if a.Address != b.Address || a.PrivateKey != b.PrivateKey || a.Index != idx {
				t.Fatalf("%s index %d is not deterministic", network, idx)
			}
			if other, dup := seen[a.Address]; dup {
				t.Fatalf("%s indexes %d and %d share the address %s", network, other, idx, a.Address)
			}
			seen[a.Address] = idx
		}
	}
}

func TestDerive_DifferentMnemonicsGiveDifferentAccounts(t *testing.T) {
	a, _ := NewHD("test test test test test test test test test test test junk")
	b, _ := NewHD("legal winner thank year wave sausage worth useful legal winner thank yellow")
	for _, network := range []domain.NetworkType{domain.EVM, domain.SVM} {
		wa, _ := a.Derive(7, network)
		wb, _ := b.Derive(7, network)
		if wa.Address == wb.Address {
			t.Errorf("%s: two wallets derived the same address for index 7", network)
		}
	}
}

func rangeU32(from, to uint32) []uint32 {
	out := make([]uint32, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}
