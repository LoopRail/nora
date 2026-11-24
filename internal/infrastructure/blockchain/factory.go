package blockchain

import (
	"fmt"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// Deps are the collaborators every chain listener needs.
type Deps struct {
	Watched   ports.AddressRegistry
	Publisher ports.Publisher
	Store     ports.BlockStore
	Status    ports.StatusUpdater
}

// NewListener builds the listener for a chain's network type. Choosing the
// adapter is an infrastructure decision, so it lives here and the application
// layer only ever sees ports.ChainListener.
func NewListener(chain domain.Chain, d Deps) (ports.ChainListener, error) {
	switch chain.NetworkType {
	case domain.EVM:
		return NewEVMListener(chain, d.Watched, d.Publisher, d.Store, d.Status), nil
	case domain.SVM:
		return NewSVMListener(chain, d.Watched, d.Publisher, d.Store, d.Status), nil
	case domain.Stellar:
		return NewStellarListener(chain, d.Watched, d.Publisher, d.Store, d.Status), nil
	default:
		return nil, fmt.Errorf("unsupported network type: %s", chain.NetworkType)
	}
}

// NewConfirmationTracker builds the tracker for a chain's network type, or nil
// when the network needs none (Stellar ledgers are final once closed).
func NewConfirmationTracker(chain domain.Chain, store ports.BlockStore, pub ports.Publisher) ports.ConfirmationTracker {
	switch chain.NetworkType {
	case domain.EVM:
		return NewEVMConfirmationTracker(chain, store, pub)
	case domain.SVM:
		return NewSVMConfirmationTracker(chain, store, pub)
	default:
		return nil
	}
}
