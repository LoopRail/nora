package blockchain

import (
	"testing"

	"github.com/LoopRail/nora/internal/domain"
)

func TestNewListener_PicksTheAdapterByNetworkType(t *testing.T) {
	d := Deps{Watched: &fakeRegistry{}, Publisher: &fakePub{}, Store: &fakeStore{}}

	for network, check := range map[domain.NetworkType]func(any) bool{
		domain.EVM:     func(l any) bool { _, ok := l.(*EVMListener); return ok },
		domain.SVM:     func(l any) bool { _, ok := l.(*SVMListener); return ok },
		domain.Stellar: func(l any) bool { _, ok := l.(*StellarListener); return ok },
	} {
		l, err := NewListener(domain.Chain{NetworkType: network}, d)
		if err != nil || !check(l) {
			t.Errorf("%s: got %T, %v", network, l, err)
		}
	}
}

func TestNewListener_RejectsUnknownNetworks(t *testing.T) {
	if l, err := NewListener(domain.Chain{NetworkType: "bitcoin"}, Deps{}); err == nil || l != nil {
		t.Errorf("got %v, %v; an unsupported network must be an error", l, err)
	}
}

func TestNewConfirmationTracker_ByNetworkType(t *testing.T) {
	store, pub := &fakeStore{}, &fakePub{}
	if _, ok := NewConfirmationTracker(domain.Chain{NetworkType: domain.EVM}, store, pub, Timing{}).(*EVMConfirmationTracker); !ok {
		t.Error("EVM chains need the EVM tracker")
	}
	if _, ok := NewConfirmationTracker(domain.Chain{NetworkType: domain.SVM}, store, pub, Timing{}).(*SVMConfirmationTracker); !ok {
		t.Error("Solana chains need the SVM tracker")
	}
	if got := NewConfirmationTracker(domain.Chain{NetworkType: domain.Stellar}, store, pub, Timing{}); got != nil {
		t.Errorf("Stellar ledgers are final on close and need no tracker, got %T", got)
	}
}
