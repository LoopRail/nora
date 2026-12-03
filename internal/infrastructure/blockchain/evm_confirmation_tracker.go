package blockchain

import (
	"context"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

const defaultConfirmationInterval = 10 * time.Second

// EVMConfirmationTracker watches pending events and promotes them to Confirmed
// once they reach the required number of confirmations.
// It also detects re-orgs by comparing the stored block hash with the canonical chain.
type EVMConfirmationTracker struct {
	chain    domain.Chain
	store    ports.BlockStore
	pub      ports.Publisher
	interval time.Duration // zero means the default
}

func NewEVMConfirmationTracker(chain domain.Chain, store ports.BlockStore, pub ports.Publisher) *EVMConfirmationTracker {
	return &EVMConfirmationTracker{
		chain: chain,
		store: store,
		pub:   pub,
	}
}

// Start blocks until ctx is cancelled.
func (ct *EVMConfirmationTracker) Start(ctx context.Context) error {
	client, err := ethclient.DialContext(ctx, ct.chain.RPC.HTTP)
	if err != nil {
		return fmt.Errorf("confirmation tracker dial: %w", err)
	}
	defer client.Close()

	ticker := time.NewTicker(orDefault(ct.interval, defaultConfirmationInterval))
	defer ticker.Stop()

	logger.Info("confirmation tracker started", "event", "tracker_init", "chain_id", ct.chain.ChainID, "confirmations", ct.chain.Confirmations)

	for {
		select {
		case <-ctx.Done():
			logger.Info("confirmation tracker shutting down", "event", "tracker_shutdown", "chain_id", ct.chain.ChainID)
			return nil
		case <-ticker.C:
			if err := ct.check(ctx, client); err != nil {
				logger.Error("confirmation check failed", "event", "confirm_check_error", "chain_id", ct.chain.ChainID, "error", err)
			}
		}
	}
}

func (ct *EVMConfirmationTracker) check(ctx context.Context, client *ethclient.Client) error {
	pending, err := ct.store.LoadPending(ctx, ct.chain.ChainID)
	if err != nil {
		return fmt.Errorf("load pending: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}

	head, err := client.BlockNumber(ctx)
	if err != nil {
		return fmt.Errorf("head block: %w", err)
	}

	for _, ev := range pending {
		if head < ev.BlockNum {
			continue // shouldn't happen, but guard anyway
		}
		confirmations := int(head - ev.BlockNum + 1)
		if confirmations < ct.chain.Confirmations {
			continue
		}

		// Re-org check: ask the node which block it has at that height and compare hashes.
		// Only the hash is needed, so don't download and decode the whole block: go-ethereum
		// cannot decode some chains' transaction types (OP-stack deposits on Base and Celo,
		// Arbitrum's internal txs), which made every deposit there stay pending forever.
		blockHash, err := blockHashAt(ctx, client, ev.BlockNum)
		if err != nil {
			logger.Warn("re-org check failed",
				"event", "reorg_check_error",
				"chain_id", ct.chain.ChainID, "block", ev.BlockNum, "error", err)
			continue
		}

		if blockHash.Hex() != ev.BlockHash {
			// Block was re-orged; drop the event.
			logger.Warn("re-org detected",
				"event", "reorg_detected",
				"chain_id", ct.chain.ChainID, "tx", ev.TxHash,
				"old_block_hash", ev.BlockHash, "new_block_hash", blockHash.Hex())
			if err := ct.store.DeletePending(ctx, ct.chain.ChainID, ev.TxHash, ev.LogIndex); err != nil {
				logger.Error("delete re-orged event failed", "event", "delete_error", "tx", ev.TxHash, "error", err)
			}
			continue
		}

		// Event is confirmed.
		ev.Status = domain.Confirmed
		ev.Timestamp = time.Now()

		if err := ct.pub.Publish(ctx, ev); err != nil {
			logger.Error("publish confirmed failed", "event", "publish_error", "tx", ev.TxHash, "error", err)
			continue
		}

		if err := ct.store.DeletePending(ctx, ct.chain.ChainID, ev.TxHash, ev.LogIndex); err != nil {
			logger.Error("delete confirmed failed", "event", "delete_error", "tx", ev.TxHash, "error", err)
		}

		logger.Info("transfer confirmed",
			"event", "transfer_confirmed",
			"chain_id", ct.chain.ChainID, "tx", ev.TxHash,
			"block", ev.BlockNum, "confirmations", confirmations)
	}

	return nil
}

// blockHashAt returns the hash the node reports for the block at height n, taken
// verbatim from eth_getBlockByNumber without decoding transactions or recomputing
// the hash locally (which can disagree with the chain's own on non-standard headers).
func blockHashAt(ctx context.Context, client *ethclient.Client, n uint64) (common.Hash, error) {
	var block struct {
		Hash *common.Hash `json:"hash"`
	}
	if err := client.Client().CallContext(ctx, &block, "eth_getBlockByNumber", hexutil.EncodeUint64(n), false); err != nil {
		return common.Hash{}, err
	}
	if block.Hash == nil {
		return common.Hash{}, fmt.Errorf("node has no block %d", n)
	}
	return *block.Hash, nil
}
