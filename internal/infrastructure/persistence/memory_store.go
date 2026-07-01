package persistence

import (
	"context"
	"sync"

	"github.com/LoopRail/nora/internal/domain"
)

// MemoryStore is an in-memory implementation of Store.
// It is safe for concurrent use and suitable for testing / single-instance runs.
type MemoryStore struct {
	mu       sync.RWMutex
	blocks   map[int64]uint64
	pending  map[int64]map[string]domain.TransferEvent // chainID -> txHash -> event
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		blocks:  make(map[int64]uint64),
		pending: make(map[int64]map[string]domain.TransferEvent),
	}
}

func (s *MemoryStore) LoadLastBlock(_ context.Context, chainID int64) (uint64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.blocks[chainID], nil
}

func (s *MemoryStore) SaveLastBlock(_ context.Context, chainID int64, block uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocks[chainID] = block
	return nil
}

func (s *MemoryStore) SavePending(_ context.Context, chainID int64, event domain.TransferEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[chainID] == nil {
		s.pending[chainID] = make(map[string]domain.TransferEvent)
	}
	s.pending[chainID][event.TxHash] = event
	return nil
}

func (s *MemoryStore) LoadPending(_ context.Context, chainID int64) ([]domain.TransferEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.pending[chainID]
	out := make([]domain.TransferEvent, 0, len(m))
	for _, ev := range m {
		out = append(out, ev)
	}
	return out, nil
}

func (s *MemoryStore) DeletePending(_ context.Context, chainID int64, txHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[chainID] != nil {
		delete(s.pending[chainID], txHash)
	}
	return nil
}

// Stats returns internal counters for health / metrics.
func (s *MemoryStore) Stats() (blocks, pendingSets int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.blocks), len(s.pending)
}
