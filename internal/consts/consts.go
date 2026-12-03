package consts

import "time"

// ---------------------------------------------------------------------------
// Network Types
// ---------------------------------------------------------------------------

const (
	NetworkEVM     = "evm"
	NetworkSVM     = "svm"
	NetworkStellar = "stellar"
	NetworkOther   = "other"
)

// ---------------------------------------------------------------------------
// Chain IDs
//
// EVM chains use their real EIP-155 chain id. Every other network has no such
// id, so it gets a fixed synthetic one inside the reserved range below. The
// registry rejects EVM ids inside the range and non-EVM ids outside it, so the
// two can never collide (Redis keys, the status API and metrics are all keyed
// by chain id).
// ---------------------------------------------------------------------------

const (
	NonEVMChainIDMin int64 = 800_000_000
	NonEVMChainIDMax int64 = 899_999_999

	ChainIDSolanaDevnet   int64 = 800_000_000
	ChainIDSolanaMainnet  int64 = 800_000_001
	ChainIDStellarTestnet int64 = 800_000_100
	ChainIDStellarMainnet int64 = 800_000_101

	// Stellar identifies its network by this passphrase, signed into every transaction.
	StellarPassphraseTestnet = "Test SDF Network ; September 2015"
	StellarPassphraseMainnet = "Public Global Stellar Network ; September 2015"

	// Solana has no chain id on the wire; a cluster is identified by its genesis hash.
	SolanaGenesisDevnet  = "EtWTRABZaYq6iMfeYKouRu166VU2xqa1wcaWoxPkrZBG"
	SolanaGenesisMainnet = "5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d"

	// LegacyChainIDSolanaMainnet is the id Solana mainnet used before the
	// reserved range existed; it collides with Ethereum mainnet.
	LegacyChainIDSolanaMainnet int64 = 1
)

// ---------------------------------------------------------------------------
// Permit Types
// ---------------------------------------------------------------------------

const (
	PermitEIP2612 = "eip2612"
	PermitNone    = ""
)

// ---------------------------------------------------------------------------
// Transfer Directions
// ---------------------------------------------------------------------------

const (
	DirectionIncoming = "incoming"
	DirectionOutgoing = "outgoing"
)

// ---------------------------------------------------------------------------
// Event / Transaction Statuses
// ---------------------------------------------------------------------------

const (
	StatusPending   = "pending"
	StatusConfirmed = "confirmed"
	StatusFailed    = "failed"
)

// ---------------------------------------------------------------------------
// Transaction Types
// ---------------------------------------------------------------------------

const (
	TxTypeDeposit    = "deposit"
	TxTypeWithdrawal = "withdrawal"
	TxTypeSweep      = "sweep"
)

// ---------------------------------------------------------------------------
// Indexer Intervals
// ---------------------------------------------------------------------------

const (
	EVMPollInterval = 12 * time.Second
	SVMPollInterval = 400 * time.Millisecond
)

// ---------------------------------------------------------------------------
// HD Wallet Derivation (BIP-44)
// ---------------------------------------------------------------------------

const (
	CoinTypeEVM    uint32 = 60
	CoinTypeSolana uint32 = 501

	// BIP44 derivation path components (unhardened)
	BIP44Purpose   uint32 = 44 // 44'
	BIP44Account0  uint32 = 0  // 0'
	BIP44ChangeExt uint32 = 0  // external
)
