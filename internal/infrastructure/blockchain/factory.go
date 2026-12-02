package blockchain

import (
	"fmt"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// Timing tunes how often listeners and trackers do their periodic work. A zero
// value for a field means "use the default", so production code can ignore it;
// tests shrink it to avoid waiting tens of seconds.
type Timing struct {
	EVMPoll      time.Duration // EVM poll mode (no WebSocket endpoint); default consts.EVMPollInterval
	EVMGapFill   time.Duration // EVM WebSocket mode safety-net scan; default 30s
	ConfirmCheck time.Duration // how often pending events are checked for confirmation; default 10s
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Deps are the collaborators every chain listener needs.
type Deps struct {
	Watched   ports.AddressRegistry
	Publisher ports.Publisher
	Store     ports.BlockStore
	Status    ports.StatusUpdater
	Timing    Timing
}

// NewListener builds the listener for a chain's network type. Choosing the
// adapter is an infrastructure decision, so it lives here and the application
// layer only ever sees ports.ChainListener.
func NewListener(chain domain.Chain, d Deps) (ports.ChainListener, error) {
	switch chain.NetworkType {
	case domain.EVM:
		l := NewEVMListener(chain, d.Watched, d.Publisher, d.Store, d.Status)
		l.pollInterval, l.gapFillInterval = d.Timing.EVMPoll, d.Timing.EVMGapFill
		return l, nil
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
func NewConfirmationTracker(chain domain.Chain, store ports.BlockStore, pub ports.Publisher, timing Timing) ports.ConfirmationTracker {
	switch chain.NetworkType {
	case domain.EVM:
		t := NewEVMConfirmationTracker(chain, store, pub)
		t.interval = timing.ConfirmCheck
		return t
	case domain.SVM:
		t := NewSVMConfirmationTracker(chain, store, pub)
		t.interval = timing.ConfirmCheck
		return t
	default:
		return nil
	}
}
