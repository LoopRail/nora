package indexer

import (
	"context"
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

func startEventProcessor(wg *sync.WaitGroup, pub *pubsub.ChannelPublisher) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for event := range pub.C() {
			if event.Status == consts.StatusPending {
				logger.Info("transfer detected (pending)",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
					"memo", event.Memo,
				)
			} else {
				logger.Info("transfer confirmed",
					"tx_hash", event.TxHash,
					"chain_id", event.ChainID,
					"from", event.From,
					"to", event.To,
					"direction", event.Direction,
					"block", event.BlockNum,
					"memo", event.Memo,
				)
			}
		}
		logger.Info("event processor shutting down")
	}()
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
