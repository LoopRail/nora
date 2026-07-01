package consts

import "time"

// ---------------------------------------------------------------------------
// Network Types
// ---------------------------------------------------------------------------

const (
	NetworkEVM   = "evm"
	NetworkSVM   = "svm"
	NetworkOther = "other"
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
	EVMPollInterval  = 12 * time.Second
	SVMPollInterval  = 400 * time.Millisecond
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
