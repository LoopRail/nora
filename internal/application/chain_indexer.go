// Package application holds the use cases. It depends only on the domain and on
// ports (interfaces); concrete adapters (chain RPC clients, Redis, ...) are
// chosen by the composition root and handed in.
package application

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// ChainIndexer runs one chain's listener until its context ends.
type ChainIndexer struct {
	ctx      context.Context
	name     string
	chain    domain.Chain
	listener ports.ChainListener
}

// NewChainIndexer wires a chain to the listener that will index it.
func NewChainIndexer(ctx context.Context, name string, chain domain.Chain, listener ports.ChainListener) *ChainIndexer {
	return &ChainIndexer{ctx: ctx, name: name, chain: chain, listener: listener}
}

// Start blocks until the listener returns. A listener error is logged rather
// than propagated: one chain failing must not stop the others.
func (ci *ChainIndexer) Start() {
	logger.Info("indexer starting", "name", ci.name, "network", ci.chain.NetworkType, "chain_id", ci.chain.ChainID)

	if err := ci.listener.Start(ci.ctx); err != nil {
		logger.Error("indexer listener exited", "name", ci.name, "error", err)
	}
}
