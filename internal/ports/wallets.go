package ports

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

// AddressDeriver turns a derivation index into the address it stands for. The caller
// supplies it because only the caller holds the master's secret; the repository never
// sees a key.
type AddressDeriver func(index uint32) (string, error)

// WalletRepository stores master wallets, the chains they are active on, and the child
// wallets derived from them.
type WalletRepository interface {
	// CreateMaster registers a master wallet. It fails with domain.ErrAlreadyExists if
	// the project already has a live master for the network and purpose, or the name
	// or secret reference is already in use.
	CreateMaster(ctx context.Context, m domain.NewMasterWallet) (domain.MasterWallet, error)
	GetMaster(ctx context.Context, id string) (domain.MasterWallet, error)
	// RetireMaster stops a master from being used for new wallets. Idempotent.
	RetireMaster(ctx context.Context, id string) error

	// EnableChain makes the master active on a chain. Idempotent; it re-enables a
	// disabled chain. Whether the chain exists and suits the master's network is the
	// caller's check, since only the caller knows the configured chains.
	EnableChain(ctx context.Context, masterID string, chainID int64) error
	// DisableChain stops watching a chain for the master. The history stays.
	DisableChain(ctx context.Context, masterID string, chainID int64) error

	// CreateWallet allocates the master's next derivation index, derives the address
	// from it, and stores the wallet, all in one transaction. If anything fails the
	// index is handed back, so issued wallets have no gaps.
	CreateWallet(ctx context.Context, w domain.NewWallet, derive AddressDeriver) (domain.Wallet, error)
	GetWallet(ctx context.Context, id string) (domain.Wallet, error)
	FindWalletByAddress(ctx context.Context, network domain.NetworkType, address string) (domain.Wallet, error)
	ListWallets(ctx context.Context, ownerRef string) ([]domain.Wallet, error)
	// RetireWallet stops a wallet being used or watched. Idempotent.
	RetireWallet(ctx context.Context, id string) error

	// MasterAddresses lists the addresses of a master's active wallets.
	MasterAddresses(ctx context.Context, masterID string) ([]string, error)

	// SetLedgerBalance says which ledger balance receives a wallet's deposits of a
	// currency (the token symbol). Idempotent for the same balance; changing it to a
	// different one is allowed only while nothing has been credited to the old one, so a
	// deposit can never be credited to two places: domain.ErrAlreadyExists otherwise.
	SetLedgerBalance(ctx context.Context, walletID, currency, ledgerBalanceID string) error
	// LedgerBalance returns that balance's id, or domain.ErrNotFound if none is set.
	LedgerBalance(ctx context.Context, walletID, currency string) (string, error)

	// WatchAddresses lists the addresses to watch on a chain: every active wallet whose
	// master is active on it. This feeds the indexer's address registry.
	WatchAddresses(ctx context.Context, chainID int64) ([]string, error)
}

// SeedProvider gives the address deriver for a master wallet's secret. It is the only
// thing that touches key material: the service asks for addresses and never sees the seed.
type SeedProvider interface {
	// Deriver loads the secret at secretRef (a vault path) and returns a function that
	// derives addresses for the network from it. It fails if the secret is missing,
	// unreadable, or not usable for the network. Errors never contain secret values.
	Deriver(ctx context.Context, secretRef string, network domain.NetworkType) (AddressDeriver, error)
}
