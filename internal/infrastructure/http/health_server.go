package http

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"time"

	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

//go:embed public
var publicFS embed.FS

type HealthServer struct {
	addr    string
	store   ports.BlockStore
	status  *StatusRegistry
	tmpl    *template.Template
	network string
	env     string
}

func NewHealthServer(addr string, store ports.BlockStore, status *StatusRegistry, network, env string) *HealthServer {
	tmplDir, _ := fs.Sub(publicFS, "public/partials")
	tmpl := template.Must(template.ParseFS(tmplDir, "*.html"))
	return &HealthServer{addr: addr, store: store, status: status, tmpl: tmpl, network: network, env: env}
}

func (h *HealthServer) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", h.handleDashboard)
	mux.HandleFunc("/favicon.svg", h.handleFavicon)
	mux.HandleFunc("/health", h.handleHealth)
	mux.HandleFunc("/api/status", h.handleAPIStatus)
	mux.HandleFunc("/api/chains", h.handleChainsHTML)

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

// handleFavicon serves the embedded logo (also used in the dashboard header).
func (h *HealthServer) handleFavicon(w http.ResponseWriter, _ *http.Request) {
	data, err := publicFS.ReadFile("public/favicon.svg")
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (h *HealthServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "network": h.network, "env": h.env})
}

func (h *HealthServer) handleAPIStatus(w http.ResponseWriter, _ *http.Request) {
	resp := map[string]any{
		"network": h.network,
		"env":     h.env,
		"chains":  h.status.All(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *HealthServer) handleChainsHTML(w http.ResponseWriter, _ *http.Request) {
	chains := h.status.All()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if len(chains) == 0 {
		fmt.Fprint(w, `<div class="empty">no chains configured</div>`)
		return
	}
	_ = h.tmpl.ExecuteTemplate(w, "chains.html", chains)
}

func (h *HealthServer) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := publicFS.ReadFile("public/index.html")
	if err != nil {
		http.Error(w, "dashboard not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}
