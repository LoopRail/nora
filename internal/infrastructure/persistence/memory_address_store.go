package persistence

import (
	"context"
	"sync"
)

// MemoryAddressRegistry is an in-memory implementation of ports.AddressRegistry.
type MemoryAddressRegistry struct {
	mu    sync.RWMutex
	addrs map[int64]map[string]struct{}
}

func NewMemoryAddressRegistry() *MemoryAddressRegistry {
	return &MemoryAddressRegistry{addrs: make(map[int64]map[string]struct{})}
}

func (r *MemoryAddressRegistry) AddAddress(_ context.Context, chainID int64, address string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.addrs[chainID] == nil {
		r.addrs[chainID] = make(map[string]struct{})
	}
	r.addrs[chainID][address] = struct{}{}
	return nil
}

func (r *MemoryAddressRegistry) RemoveAddress(_ context.Context, chainID int64, address string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.addrs[chainID] != nil {
		delete(r.addrs[chainID], address)
	}
	return nil
}

func (r *MemoryAddressRegistry) HasAddress(_ context.Context, chainID int64, address string) (bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.addrs[chainID][address]
	return ok, nil
}
