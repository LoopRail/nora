package indexer

import (
	"context"
	"strconv"
	"sync"

	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	httpsrv "github.com/LoopRail/nora/internal/infrastructure/http"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
	"github.com/LoopRail/nora/internal/infrastructure/sentry"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// The functions below each start one kind of long-running worker and register it
// with a WaitGroup, so run can wait for all of them on shutdown.

func startHealthServer(wg *sync.WaitGroup, ctx context.Context, addr string, store ports.BlockStore, status *httpsrv.StatusRegistry, network, env string) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		h := httpsrv.NewHealthServer(addr, store, status, network, env)
		if err := h.Start(ctx); err != nil {
			logger.Error("health server exited", "error", err)
		}
	}()
}

// eventHandler stores a transfer the indexer saw. *application.TransferRecorder is the
// real one; nil means there is no database and events are only logged.
type eventHandler interface {
	Handle(ctx context.Context, ev domain.TransferEvent) error
}

// startEventProcessor drains the event channel until it is closed and empty. Every event is
// logged and, when handler is not nil, stored. A failure to store one event is reported
// (logged as an error and sent to Sentry) and does not stop the loop: the next event may be fine.
func startEventProcessor(wg *sync.WaitGroup, ctx context.Context, pub *pubsub.ChannelPublisher, handler eventHandler) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for event := range pub.C() {
			logEvent(event)
			if handler == nil {
				continue
			}
			if err := handler.Handle(ctx, event); err != nil {
				logger.Error("transfer was not stored", "chain_id", event.ChainID, "tx_hash", event.TxHash, "log_index", event.LogIndex, "error", err)
				sentry.CaptureError(err, map[string]string{"chain_id": strconv.FormatInt(event.ChainID, 10), "tx_hash": event.TxHash})
			}
		}
		logger.Info("event processor shutting down")
	}()
}

func logEvent(event domain.TransferEvent) {
	msg := "transfer confirmed"
	if event.Status == consts.StatusPending {
		msg = "transfer detected (pending)"
	}
	logger.Info(msg,
		"tx_hash", event.TxHash,
		"chain_id", event.ChainID,
		"from", event.From,
		"to", event.To,
		"direction", event.Direction,
		"block", event.BlockNum,
		"memo", event.Memo,
	)
}

func startChainIndexer(wg *sync.WaitGroup, ctx context.Context, name string, chain domain.Chain, deps blockchain.Deps, status *httpsrv.StatusRegistry) {
	listener, err := blockchain.NewListener(chain, deps)
	if err != nil {
		logger.Error("failed to create indexer", "chain", name, "error", err)
		sentry.CaptureTransferError(name, chain.ChainID, err)
		status.SetError(chain.ChainID, err.Error())
		return
	}
	ci := application.NewChainIndexer(ctx, name, chain, listener)

	wg.Add(1)
	go func() {
		defer wg.Done()
		status.SetRunning(chain.ChainID)
		logger.Info("starting chain indexer", "chain", name)
		ci.Start()
		status.SetStopped(chain.ChainID)
		logger.Info("chain indexer stopped", "chain", name)
	}()
}

func startConfirmationTracker(wg *sync.WaitGroup, ctx context.Context, name string, ct ports.ConfirmationTracker) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting confirmation tracker", "chain", name)
		if err := ct.Start(ctx); err != nil {
			logger.Error("confirmation tracker exited", "chain", name, "error", err)
		}
		logger.Info("confirmation tracker stopped", "chain", name)
	}()
}
