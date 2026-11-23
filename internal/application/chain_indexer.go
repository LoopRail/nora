package application

import (
	"context"
	"fmt"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// ChainIndexer orchestrates a chain-specific listener for token transfers.
// It delegates to EVMListener or SVMListener depending on the chain type.
type ChainIndexer struct {
	ctx     context.Context
	name    string
	chain   config.ChainConfig
	watched ports.AddressRegistry
	pub     ports.Publisher

	listener ports.ChainListener
}

func NewChainIndexer(
	ctx context.Context,
	name string,
	chain config.ChainConfig,
	watched ports.AddressRegistry,
	pub ports.Publisher,
	store ports.BlockStore,
	status ports.StatusUpdater,
	reset bool,
) (*ChainIndexer, error) {
	ci := &ChainIndexer{
		ctx:     ctx,
		name:    name,
		chain:   chain,
		watched: watched,
		pub:     pub,
	}

	switch chain.NetworkType {
	case domain.EVM:
		ci.listener = blockchain.NewEVMListener(chain, watched, pub, store, status, reset)
	case domain.SVM:
		ci.listener = blockchain.NewSVMListener(chain, watched, pub, store, status, reset)
	case domain.Stellar:
		ci.listener = blockchain.NewStellarListener(chain, watched, pub, store, status, reset)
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
