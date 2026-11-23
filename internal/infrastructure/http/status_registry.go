package http

import (
	"sync"
	"time"
)

type ChainStatus struct {
	Name         string    `json:"name"`
	ChainID      int64     `json:"chain_id"`
	NetworkType  string    `json:"network_type"`
	State        string    `json:"state"`
	HeadBlock    uint64    `json:"head_block"`
	LastBlock    uint64    `json:"last_block"`
	BlocksBehind uint64    `json:"blocks_behind"`
	SyncStatus   string    `json:"sync_status"`
	Error        string    `json:"error,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type StatusRegistry struct {
	mu     sync.RWMutex
	chains map[int64]*ChainStatus
}

func NewStatusRegistry() *StatusRegistry {
	return &StatusRegistry{
		chains: make(map[int64]*ChainStatus),
	}
}

func (r *StatusRegistry) Register(name string, chainID int64, networkType string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chains[chainID] = &ChainStatus{
		Name:        name,
		ChainID:     chainID,
		NetworkType: networkType,
		State:       "starting",
		SyncStatus:  "syncing",
		UpdatedAt:   time.Now(),
	}
}

func (r *StatusRegistry) SetRunning(chainID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.chains[chainID]; ok {
		c.State = "running"
		c.Error = ""
		r.updateSyncStatus(c)
		c.UpdatedAt = time.Now()
	}
}

func (r *StatusRegistry) SetScanning(chainID int64, headBlock, lastBlock uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.chains[chainID]; ok {
		c.State = "scanning"
		c.HeadBlock = headBlock
		c.LastBlock = lastBlock
		c.Error = ""
		r.updateSyncStatus(c)
		c.UpdatedAt = time.Now()
	}
}

func (r *StatusRegistry) SetError(chainID int64, err string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.chains[chainID]; ok {
		c.State = "error"
		c.Error = err
		c.UpdatedAt = time.Now()
	}
}

func (r *StatusRegistry) SetStopped(chainID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.chains[chainID]; ok {
		c.State = "stopped"
		c.UpdatedAt = time.Now()
	}
}

func (r *StatusRegistry) updateSyncStatus(c *ChainStatus) {
	if c.HeadBlock == 0 || c.LastBlock == 0 {
		c.SyncStatus = "syncing"
		c.BlocksBehind = 0
		return
	}
	if c.LastBlock >= c.HeadBlock {
		c.BlocksBehind = 0
		c.SyncStatus = "synced"
	} else {
		c.BlocksBehind = c.HeadBlock - c.LastBlock
		c.SyncStatus = "syncing"
	}
}

func (r *StatusRegistry) All() []ChainStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ChainStatus, 0, len(r.chains))
	for _, c := range r.chains {
		out = append(out, *c)
	}
	return out
}
