package blockchain

import (
	"context"
	"fmt"
	"math/big"
	"time"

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

		// Re-org check: fetch the block by number and compare hash.
		block, err := client.BlockByNumber(ctx, new(big.Int).SetUint64(ev.BlockNum))
		if err != nil {
			logger.Warn("re-org check failed",
				"event", "reorg_check_error",
				"chain_id", ct.chain.ChainID, "block", ev.BlockNum, "error", err)
			continue
		}

		if block.Hash().Hex() != ev.BlockHash {
			// Block was re-orged; drop the event.
			logger.Warn("re-org detected",
				"event", "reorg_detected",
				"chain_id", ct.chain.ChainID, "tx", ev.TxHash,
				"old_block_hash", ev.BlockHash, "new_block_hash", block.Hash().Hex())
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
