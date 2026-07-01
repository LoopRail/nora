package indexer

import (
	"sync"

	"github.com/LoopRail/nora/internal/types"
)

type AddressRegistry struct {
	mu    sync.RWMutex
	addrs map[types.Address]struct{}
}

func NewAddressRegistry() *AddressRegistry {
	return &AddressRegistry{addrs: make(map[types.Address]struct{})}
}

func (r *AddressRegistry) Add(addr types.Address) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addrs[addr] = struct{}{}
}

func (r *AddressRegistry) Has(addr types.Address) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.addrs[addr]
	return ok
}
