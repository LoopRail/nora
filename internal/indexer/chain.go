package indexer

import (
	"context"
	"fmt"

	"github.com/LoopRail/nora/internal/config"
	"github.com/LoopRail/nora/internal/logger"
	noraTypes "github.com/LoopRail/nora/internal/types"
)

// ChainIndexer orchestrates a chain-specific listener for token transfers.
// It delegates to EVMListener or SVMListener depending on the chain type.
type ChainIndexer struct {
	ctx     context.Context
	name    string
	chain   config.ChainConfig
	watched *AddressRegistry
	pub     Publisher

	listener ChainListener
}

func NewChainIndexer(
	ctx context.Context,
	name string,
	chain config.ChainConfig,
	watched *AddressRegistry,
	pub Publisher,
	store Store,
) (*ChainIndexer, error) {
	ci := &ChainIndexer{
		ctx:     ctx,
		name:    name,
		chain:   chain,
		watched: watched,
		pub:     pub,
	}

	switch chain.NetworkType {
	case noraTypes.EVM:
		ci.listener = NewEVMListener(chain, watched, pub, store)
	case noraTypes.SVM:
		ci.listener = NewSVMListener(chain, watched, pub)
	default:
		return nil, fmt.Errorf("unsupported network type: %s", chain.NetworkType)
	}

	return ci, nil
}

func (ci *ChainIndexer) Start() {
	logger.Info("indexer starting", "name", ci.name, "network", ci.chain.NetworkType, "chain_id", ci.chain.ChainID)

	if err := ci.listener.Start(ci.ctx); err != nil {
		logger.Error("indexer listener exited", "name", ci.name, "error", err)
	}
}
