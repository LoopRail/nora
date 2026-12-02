package blockchain

import (
	"context"
	"fmt"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

const (
	defaultSVMConfirmationInterval = 10 * time.Second
	// svmDropAfter is how long an unknown signature is tolerated before the
	// pending event is treated as dropped (never landed / forked out).
	svmDropAfter = 5 * time.Minute
	// svmStatusBatch is the max signatures per getSignatureStatuses call.
	svmStatusBatch = 256
)

// SVMConfirmationTracker promotes pending Solana events to Confirmed once
// their transaction is finalized, and discards ones that failed or vanished.
type SVMConfirmationTracker struct {
	chain    domain.Chain
	store    ports.BlockStore
	pub      ports.Publisher
	now      func() time.Time
	interval time.Duration // zero means the default
}

func NewSVMConfirmationTracker(chain domain.Chain, store ports.BlockStore, pub ports.Publisher) *SVMConfirmationTracker {
	return &SVMConfirmationTracker{chain: chain, store: store, pub: pub, now: time.Now}
}

// Start blocks until ctx is cancelled.
func (ct *SVMConfirmationTracker) Start(ctx context.Context) error {
	client := rpc.New(ct.chain.RPC.HTTP)

	ticker := time.NewTicker(orDefault(ct.interval, defaultSVMConfirmationInterval))
	defer ticker.Stop()

	logger.Info("svm confirmation tracker started", "event", "tracker_init", "chain_id", ct.chain.ChainID)

	for {
		select {
		case <-ctx.Done():
			logger.Info("svm confirmation tracker shutting down", "event", "tracker_shutdown", "chain_id", ct.chain.ChainID)
			return nil
		case <-ticker.C:
			if err := ct.check(ctx, client); err != nil {
				logger.Error("svm confirmation check failed", "event", "confirm_check_error", "chain_id", ct.chain.ChainID, "error", err)
			}
		}
	}
}

type svmAction int

const (
	svmKeep svmAction = iota
	svmConfirm
	svmDrop
)

// decideSVM maps a signature status to what should happen to a pending event.
// st is nil when the cluster doesn't know the signature.
func decideSVM(ev domain.TransferEvent, st *rpc.SignatureStatusesResult, now time.Time) svmAction {
	if st == nil {
		if now.Sub(ev.Timestamp) > svmDropAfter {
			return svmDrop
		}
		return svmKeep
	}
	if st.Err != nil {
		return svmDrop
	}
	if st.ConfirmationStatus == rpc.ConfirmationStatusFinalized {
		return svmConfirm
	}
	return svmKeep
}

func (ct *SVMConfirmationTracker) check(ctx context.Context, client *rpc.Client) error {
	pending, err := ct.store.LoadPending(ctx, ct.chain.ChainID)
	if err != nil {
		return fmt.Errorf("load pending: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}

	statuses, err := fetchStatuses(ctx, client, pending)
	if err != nil {
		return err
	}

	for _, ev := range pending {
		switch decideSVM(ev, statuses[ev.TxHash], ct.now()) {
		case svmConfirm:
			ev.Status = domain.Confirmed
			ev.Timestamp = ct.now()
			if err := ct.pub.Publish(ctx, ev); err != nil {
				logger.Error("publish confirmed failed", "event", "publish_error", "tx", ev.TxHash, "error", err)
				continue
			}
			if err := ct.store.DeletePending(ctx, ct.chain.ChainID, ev.TxHash, ev.LogIndex); err != nil {
				logger.Error("delete confirmed failed", "event", "delete_error", "tx", ev.TxHash, "error", err)
			}
			logger.Info("transfer confirmed", "event", "transfer_confirmed", "chain_id", ct.chain.ChainID, "tx", ev.TxHash, "slot", ev.BlockNum)
		case svmDrop:
			logger.Warn("pending transfer dropped (failed or not found)", "event", "transfer_dropped", "chain_id", ct.chain.ChainID, "tx", ev.TxHash)
			if err := ct.store.DeletePending(ctx, ct.chain.ChainID, ev.TxHash, ev.LogIndex); err != nil {
				logger.Error("delete dropped failed", "event", "delete_error", "tx", ev.TxHash, "error", err)
			}
		}
	}
	return nil
}

// fetchStatuses looks up the status of every distinct signature in batches.
// Signatures that can't be parsed map to a failed status so they get dropped.
func fetchStatuses(ctx context.Context, client *rpc.Client, events []domain.TransferEvent) (map[string]*rpc.SignatureStatusesResult, error) {
	out := make(map[string]*rpc.SignatureStatusesResult, len(events))

	seen := make(map[string]struct{}, len(events))
	var sigs []solana.Signature
	for _, ev := range events {
		if _, ok := seen[ev.TxHash]; ok {
			continue
		}
		seen[ev.TxHash] = struct{}{}
		sig, err := solana.SignatureFromBase58(ev.TxHash)
		if err != nil {
			logger.Warn("invalid pending signature", "tx", ev.TxHash, "error", err)
			out[ev.TxHash] = &rpc.SignatureStatusesResult{Err: "invalid signature"}
			continue
		}
		sigs = append(sigs, sig)
	}

	for start := 0; start < len(sigs); start += svmStatusBatch {
		end := start + svmStatusBatch
		if end > len(sigs) {
			end = len(sigs)
		}
		batch := sigs[start:end]
		res, err := client.GetSignatureStatuses(ctx, true, batch...)
		if err != nil {
			return nil, fmt.Errorf("get signature statuses: %w", err)
		}
		for i, st := range res.Value {
			if i < len(batch) {
				out[batch[i].String()] = st
			}
		}
	}
	return out, nil
}
