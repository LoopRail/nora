package domain

import (
	"fmt"
	"math/big"
	"strings"
	"time"
)

// --- Master wallets ------------------------------------------------------------------

type MasterPurpose string
type MasterStatus string

const (
	MasterCustody    MasterPurpose = "custody"
	MasterTreasury   MasterPurpose = "treasury"
	MasterSettlement MasterPurpose = "settlement"

	MasterActive  MasterStatus = "active"
	MasterRetired MasterStatus = "retired"
)

func (p MasterPurpose) valid() bool {
	return p == MasterCustody || p == MasterTreasury || p == MasterSettlement
}

// MasterWallet is a project's root for a whole network, with its own key. The secret
// itself stays in the vault; SecretRef says where. On an EVM network one key controls
// the same address on every EVM chain, so a master is active on a list of chains, not
// tied to one.
type MasterWallet struct {
	ID         string
	Name       string
	ProjectRef string
	Network    NetworkType
	SchemeID   string
	Purpose    MasterPurpose
	SecretRef  string
	Status     MasterStatus
	// Chains are the chain ids the master is currently active on.
	Chains    []int64
	CreatedAt time.Time
}

// NewMasterWallet is what a caller supplies to create a master wallet.
type NewMasterWallet struct {
	Name       string
	ProjectRef string
	Network    NetworkType
	Purpose    MasterPurpose
	// SecretRef is a vault path or key name, never the secret itself.
	SecretRef string
	// SchemeID is the derivation scheme; empty means the network's current scheme.
	SchemeID string
}

func (n NewMasterWallet) Validate() error {
	switch {
	case strings.TrimSpace(n.Name) == "":
		return fmt.Errorf("%w: master wallet needs a name", ErrInvalid)
	case strings.TrimSpace(n.ProjectRef) == "":
		return fmt.Errorf("%w: master wallet needs a project", ErrInvalid)
	case strings.TrimSpace(n.SecretRef) == "":
		return fmt.Errorf("%w: master wallet needs a secret reference", ErrInvalid)
	case !n.Purpose.valid():
		return fmt.Errorf("%w: unknown master wallet purpose %q", ErrInvalid, n.Purpose)
	case n.Network != EVM && n.Network != SVM && n.Network != Stellar:
		return fmt.Errorf("%w: unsupported network %q", ErrInvalid, n.Network)
	}
	return nil
}

// --- Child wallets -------------------------------------------------------------------

type WalletKind string
type WalletPurpose string
type WalletStatus string

const (
	WalletPermanent WalletKind = "permanent"
	WalletTemporary WalletKind = "temporary"

	WalletDeposit    WalletPurpose = "deposit"
	WalletSettlement WalletPurpose = "settlement"
	WalletSweep      WalletPurpose = "sweep"

	WalletActive   WalletStatus = "active"
	WalletDisabled WalletStatus = "disabled"
	WalletRetired  WalletStatus = "retired"
)

// Wallet is an address derived from a master wallet. Only the index and address are
// stored; the private key is re-derived when needed.
type Wallet struct {
	ID              string
	MasterID        string
	Network         NetworkType
	DerivationIndex uint32
	Address         string // canonical form: see CanonicalAddress
	// OwnerRef is the consuming system's id for who the wallet belongs to. Empty for
	// settlement and sweep wallets, which belong to no user.
	OwnerRef  string
	Kind      WalletKind
	Purpose   WalletPurpose
	Label     string
	ExpiresAt *time.Time // set for temporary wallets only
	Status    WalletStatus
	CreatedAt time.Time
	RetiredAt *time.Time
}

// NewWallet is what a caller supplies to create a child wallet. Kind and Purpose
// default to a permanent deposit wallet.
type NewWallet struct {
	MasterID  string
	OwnerRef  string
	Kind      WalletKind
	Purpose   WalletPurpose
	Label     string
	ExpiresAt *time.Time
}

// WithDefaults fills Kind and Purpose when they are empty.
func (n NewWallet) WithDefaults() NewWallet {
	if n.Kind == "" {
		n.Kind = WalletPermanent
	}
	if n.Purpose == "" {
		n.Purpose = WalletDeposit
	}
	return n
}

// Validate applies the same rules the database enforces, so a mistake is reported
// clearly instead of as a constraint name. now is the reference for expiry.
func (n NewWallet) Validate(now time.Time) error {
	n = n.WithDefaults()
	switch {
	case strings.TrimSpace(n.MasterID) == "":
		return fmt.Errorf("%w: wallet needs a master wallet", ErrInvalid)
	case n.Kind != WalletPermanent && n.Kind != WalletTemporary:
		return fmt.Errorf("%w: unknown wallet kind %q", ErrInvalid, n.Kind)
	case n.Purpose != WalletDeposit && n.Purpose != WalletSettlement && n.Purpose != WalletSweep:
		return fmt.Errorf("%w: unknown wallet purpose %q", ErrInvalid, n.Purpose)
	case n.Kind == WalletTemporary && n.ExpiresAt == nil:
		return fmt.Errorf("%w: a temporary wallet needs an expiry", ErrInvalid)
	case n.Kind == WalletTemporary && !n.ExpiresAt.After(now):
		return fmt.Errorf("%w: a temporary wallet's expiry must be in the future", ErrInvalid)
	case n.Kind == WalletPermanent && n.ExpiresAt != nil:
		return fmt.Errorf("%w: a permanent wallet cannot expire", ErrInvalid)
	case n.Purpose != WalletDeposit && n.Kind != WalletTemporary:
		return fmt.Errorf("%w: a %s wallet must be temporary", ErrInvalid, n.Purpose)
	case n.Purpose == WalletDeposit && strings.TrimSpace(n.OwnerRef) == "":
		return fmt.Errorf("%w: a deposit wallet needs an owner", ErrInvalid)
	}
	return nil
}

// --- Transfers -----------------------------------------------------------------------

type TransferStatus string

const (
	TransferPending   TransferStatus = "pending"
	TransferConfirmed TransferStatus = "confirmed"
	// TransferDropped: it was seen but did not stay on the chain (a re-org). It can be
	// seen again and become pending once more.
	TransferDropped TransferStatus = "dropped"
)

// Transfer is a token movement to or from one of our wallets, kept permanently. It is
// also the durable hand-off to the ledger: confirmed incoming transfers that are not
// yet credited are the work queue.
type Transfer struct {
	ID       string
	ChainID  int64
	TxHash   string
	LogIndex uint

	MasterID string
	WalletID string

	Direction Direction
	Token     string // contract / mint / issuer, as configured
	Symbol    string
	From      string
	To        string
	Amount    *big.Int // base units

	BlockNumber uint64
	BlockHash   string
	Memo        string

	Status TransferStatus

	// LedgerReference is the idempotency key for the ledger: it is the same every time
	// this transfer is sent, so a retry can never credit twice.
	LedgerReference     string
	LedgerTransactionID string
	CreditedAt          *time.Time

	DetectedAt  time.Time
	ConfirmedAt *time.Time
	DroppedAt   *time.Time
}

// Credited reports whether the ledger has recorded the transfer.
func (t Transfer) Credited() bool { return t.CreditedAt != nil }

// CanonicalAddress returns the form addresses are stored and compared in. EVM
// addresses are case-insensitive (checksum casing is only a typo guard), so they are
// lower-cased; Solana and Stellar addresses are case-sensitive and kept as given.
func CanonicalAddress(network NetworkType, addr string) string {
	addr = strings.TrimSpace(addr)
	if network == EVM {
		return strings.ToLower(addr)
	}
	return addr
}
