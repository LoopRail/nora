package domain

import (
	"errors"
	"testing"
	"time"
)

func TestCanonicalAddress(t *testing.T) {
	tests := []struct {
		network NetworkType
		in, out string
	}{
		{EVM, "0xF39Fd6e51aad88F6F4ce6aB8827279cffFb92266", "0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266"},
		{EVM, "  0xABC  ", "0xabc"},
		{SVM, "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932", "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932"}, // case-sensitive
		{Stellar, "GABC", "GABC"},
	}
	for _, tt := range tests {
		if got := CanonicalAddress(tt.network, tt.in); got != tt.out {
			t.Errorf("CanonicalAddress(%s, %q) = %q, want %q", tt.network, tt.in, got, tt.out)
		}
	}
}

func TestNewMasterWallet_Validate(t *testing.T) {
	ok := NewMasterWallet{Name: "n", ProjectRef: "p", Network: EVM, Purpose: MasterCustody, SecretRef: "vault://x"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*NewMasterWallet){
		"blank name":      func(n *NewMasterWallet) { n.Name = "  " },
		"no project":      func(n *NewMasterWallet) { n.ProjectRef = "" },
		"no secret":       func(n *NewMasterWallet) { n.SecretRef = "" },
		"unknown purpose": func(n *NewMasterWallet) { n.Purpose = "hot" },
		"unknown network": func(n *NewMasterWallet) { n.Network = "bitcoin" },
		"other network":   func(n *NewMasterWallet) { n.Network = Other },
	} {
		n := ok
		mutate(&n)
		if err := n.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	for _, p := range []MasterPurpose{MasterCustody, MasterTreasury, MasterSettlement} {
		n := ok
		n.Purpose = p
		if err := n.Validate(); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestNewWallet_ValidateMirrorsTheDatabaseRules(t *testing.T) {
	now := time.Now()
	later, earlier := now.Add(time.Hour), now.Add(-time.Hour)
	tests := []struct {
		name string
		w    NewWallet
		ok   bool
	}{
		{"permanent deposit (the defaults)", NewWallet{MasterID: "m", OwnerRef: "u"}, true},
		{"temporary deposit", NewWallet{MasterID: "m", OwnerRef: "u", Kind: WalletTemporary, ExpiresAt: &later}, true},
		{"ownerless temporary settlement", NewWallet{MasterID: "m", Kind: WalletTemporary, Purpose: WalletSettlement, ExpiresAt: &later}, true},
		{"ownerless temporary sweep", NewWallet{MasterID: "m", Kind: WalletTemporary, Purpose: WalletSweep, ExpiresAt: &later}, true},
		{"no master", NewWallet{OwnerRef: "u"}, false},
		{"deposit with no owner", NewWallet{MasterID: "m"}, false},
		{"temporary with no expiry", NewWallet{MasterID: "m", OwnerRef: "u", Kind: WalletTemporary}, false},
		{"temporary already expired", NewWallet{MasterID: "m", OwnerRef: "u", Kind: WalletTemporary, ExpiresAt: &earlier}, false},
		{"permanent that expires", NewWallet{MasterID: "m", OwnerRef: "u", ExpiresAt: &later}, false},
		{"permanent settlement", NewWallet{MasterID: "m", Purpose: WalletSettlement}, false},
		{"permanent sweep", NewWallet{MasterID: "m", Purpose: WalletSweep}, false},
		{"unknown kind", NewWallet{MasterID: "m", OwnerRef: "u", Kind: "ephemeral"}, false},
		{"unknown purpose", NewWallet{MasterID: "m", OwnerRef: "u", Purpose: "airdrop"}, false},
	}
	for _, tt := range tests {
		err := tt.w.Validate(now)
		if tt.ok && err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		if !tt.ok && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", tt.name, err)
		}
	}
}

func TestTransferCredited(t *testing.T) {
	var tr Transfer
	if tr.Credited() {
		t.Error("a new transfer is not credited")
	}
	at := time.Now()
	tr.CreditedAt = &at
	if !tr.Credited() {
		t.Error("a transfer with a credit time is credited")
	}
}
