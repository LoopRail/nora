package domain

import (
	"math/big"
	"time"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/ethereum/go-ethereum/common"
)

type TxType string
type TxStatus string

const (
	TxTypeDeposit    TxType = TxType(consts.TxTypeDeposit)
	TxTypeWithdrawal TxType = TxType(consts.TxTypeWithdrawal)
	TxTypeSweep      TxType = TxType(consts.TxTypeSweep)

	TxStatusPending   TxStatus = TxStatus(consts.StatusPending)
	TxStatusConfirmed TxStatus = TxStatus(consts.StatusConfirmed)
	TxStatusFailed    TxStatus = TxStatus(consts.StatusFailed)
)

// DepositEvent is published by the indexer to the Redis deposit queue
// after a Transfer event is confirmed on-chain.
type DepositEvent struct {
	Chain      string         `json:"chain"`
	TxHash     string         `json:"tx_hash"`
	LogIndex   uint           `json:"log_index"`
	Token      string         `json:"token"` // symbol e.g. "USDC"
	TokenAddr  common.Address `json:"token_addr"`
	From       common.Address `json:"from"`
	To         common.Address `json:"to"`     // the deposit address
	Amount     *big.Int       `json:"amount"` // raw uint256
	BlockNum   uint64         `json:"block_num"`
	DetectedAt time.Time      `json:"detected_at"`
}

// SweepJob is consumed by the sweeper from the Redis deposit queue.
type SweepJob struct {
	DepositEvent
	DerivationIndex uint32 `json:"derivation_index"`
}

// WithdrawalJob is pushed to the Redis withdrawal queue by the API
// when a user initiates an outgoing transfer.
type WithdrawalJob struct {
	UserID    string         `json:"user_id"`
	Chain     string         `json:"chain"`
	Token     string         `json:"token"`
	ToAddress common.Address `json:"to_address"`
	Amount    *big.Int       `json:"amount"`
	RefID     string         `json:"ref_id"` // idempotency key
}
