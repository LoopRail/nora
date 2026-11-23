package domain

import (
	"math/big"
	"time"

	"github.com/LoopRail/nora/internal/consts"
)

type Direction string
type EventStatus string

const (
	Incoming Direction = Direction(consts.DirectionIncoming)
	Outgoing Direction = Direction(consts.DirectionOutgoing)
)

const (
	Pending   EventStatus = EventStatus(consts.StatusPending)
	Confirmed EventStatus = EventStatus(consts.StatusConfirmed)
)

type TransferEvent struct {
	TxHash    string   `json:"tx_hash"`
	LogIndex  uint     `json:"log_index"`
	ChainID   int64    `json:"chain_id"`
	Token     Address  `json:"token"`
	From      Address  `json:"from"`
	To        Address  `json:"to"`
	Amount    *big.Int `json:"amount"`
	BlockNum  uint64   `json:"block_num"`
	BlockHash string   `json:"block_hash"`
	// Memo routes a payment to a user on chains that share deposit accounts
	// (Stellar memo text/id/hash, or the id of a muxed address). Empty elsewhere.
	Memo      string      `json:"memo,omitempty"`
	Direction Direction   `json:"direction"`
	Status    EventStatus `json:"status"`
	Timestamp time.Time   `json:"timestamp"`
}
