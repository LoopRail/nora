package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/LoopRail/nora/internal/infrastructure/logger"
	"github.com/LoopRail/nora/internal/ports"
)

// HealthServer exposes HTTP endpoints for health and metrics.
type HealthServer struct {
	addr  string
	store ports.BlockStore
}

func NewHealthServer(addr string, store ports.BlockStore) *HealthServer {
	return &HealthServer{addr: addr, store: store}
}

// Start blocks until ctx is cancelled.
func (h *HealthServer) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", h.handleHealth)
	mux.HandleFunc("/metrics", h.handleMetrics)

	srv := &http.Server{
		Addr:    h.addr,
		Handler: mux,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	logger.Info("health server starting", "addr", h.addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("health server: %w", err)
	}
	return nil
}

func (h *HealthServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	resp := map[string]string{"status": "ok"}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *HealthServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	blocks, pendingSets, err := h.store.Stats(r.Context())
	if err != nil {
		http.Error(w, `{"error":"stats unavailable"}`, http.StatusInternalServerError)
		return
	}
	resp := map[string]any{
		"chains_tracked": blocks,
		"pending_chains": pendingSets,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
