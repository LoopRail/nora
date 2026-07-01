package domain

import "sync"

type AddressRegistry struct {
	mu    sync.RWMutex
	addrs map[Address]struct{}
}

func NewAddressRegistry() *AddressRegistry {
	return &AddressRegistry{addrs: make(map[Address]struct{})}
}

func (r *AddressRegistry) Add(addr Address) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addrs[addr] = struct{}{}
}

func (r *AddressRegistry) Has(addr Address) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.addrs[addr]
	return ok
}
