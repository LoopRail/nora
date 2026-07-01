package blockchain

import (
	"context"
	"fmt"
	"time"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/LoopRail/nora/internal/ports"
)

const svmPollInterval = consts.SVMPollInterval

// SVMListener listens for SPL token transfers on Solana.
// TODO: implement actual Solana websocket + polling.
type SVMListener struct {
	chain   config.ChainConfig
	watched *domain.AddressRegistry
	pub     ports.Publisher
}

func NewSVMListener(chain config.ChainConfig, watched *domain.AddressRegistry, pub ports.Publisher) *SVMListener {
	return &SVMListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
	}
}

func (s *SVMListener) Start(ctx context.Context) error {
	logger.Info("svm listener starting (not yet implemented)", "chain_id", s.chain.ChainID)

	ticker := time.NewTicker(svmPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			// TODO: poll Solana RPC for SPL token transfers
			// involving watched addresses.
		}
	}
}

// Unsupported returns an error for methods that should not be called
// until the SVM listener is fully implemented.
func (s *SVMListener) unsupported() error {
	return fmt.Errorf("svm listener not yet implemented")
}
