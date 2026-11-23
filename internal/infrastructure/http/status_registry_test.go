package http

import "testing"

func get(t *testing.T, r *StatusRegistry, id int64) ChainStatus {
	t.Helper()
	for _, c := range r.All() {
		if c.ChainID == id {
			return c
		}
	}
	t.Fatalf("chain %d not registered", id)
	return ChainStatus{}
}

func TestStatusRegistry_Lifecycle(t *testing.T) {
	r := NewStatusRegistry()
	r.Register("base", 8453, "evm")

	if c := get(t, r, 8453); c.State != "starting" || c.SyncStatus != "syncing" || c.Name != "base" {
		t.Errorf("after register: %+v", c)
	}

	r.SetRunning(8453)
	if c := get(t, r, 8453); c.State != "running" {
		t.Errorf("after SetRunning: %+v", c)
	}

	r.SetError(8453, "boom")
	if c := get(t, r, 8453); c.State != "error" || c.Error != "boom" {
		t.Errorf("after SetError: %+v", c)
	}

	r.SetScanning(8453, 100, 100)
	if c := get(t, r, 8453); c.State != "scanning" || c.Error != "" || c.SyncStatus != "synced" || c.BlocksBehind != 0 {
		t.Errorf("after SetScanning: %+v", c)
	}

	r.SetStopped(8453)
	if c := get(t, r, 8453); c.State != "stopped" {
		t.Errorf("after SetStopped: %+v", c)
	}
}

func TestStatusRegistry_SyncStatus(t *testing.T) {
	tests := []struct {
		name       string
		head, last uint64
		wantStatus string
		wantBehind uint64
	}{
		{"unknown head", 0, 5, "syncing", 0},
		{"unknown last", 5, 0, "syncing", 0},
		{"behind", 110, 100, "syncing", 10},
		{"caught up", 100, 100, "synced", 0},
		{"last ahead of head", 100, 101, "synced", 0},
	}
	for _, tt := range tests {
		r := NewStatusRegistry()
		r.Register("c", 1, "evm")
		r.SetScanning(1, tt.head, tt.last)
		if c := get(t, r, 1); c.SyncStatus != tt.wantStatus || c.BlocksBehind != tt.wantBehind {
			t.Errorf("%s: got %q/%d, want %q/%d", tt.name, c.SyncStatus, c.BlocksBehind, tt.wantStatus, tt.wantBehind)
		}
	}
}

func TestStatusRegistry_UnknownChainIsIgnored(t *testing.T) {
	r := NewStatusRegistry()
	r.SetRunning(42)
	r.SetScanning(42, 1, 1)
	r.SetError(42, "x")
	r.SetStopped(42)
	if n := len(r.All()); n != 0 {
		t.Errorf("registry grew to %d entries", n)
	}
}

func TestStatusRegistry_ConcurrentUse(t *testing.T) {
	r := NewStatusRegistry()
	r.Register("c", 1, "evm")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			r.SetScanning(1, uint64(i+1), uint64(i))
		}
	}()
	for i := 0; i < 500; i++ {
		_ = r.All()
	}
	<-done
}
