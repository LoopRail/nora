package grafana

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

func chains() map[string]config.ChainConfig {
	return map[string]config.ChainConfig{
		"solana": {NetworkType: domain.SVM},
		"base":   {NetworkType: domain.EVM},
	}
}

func TestBuildDashboard_PanelsPerChainSortedByName(t *testing.T) {
	d := buildDashboard(chains())
	raw, _ := json.Marshal(d)
	s := string(raw)

	for _, want := range []string{`chain=\"base\"`, `chain=\"solana\"`, "transfer_detected", "transfer_confirmed", "EVM", "SVM"} {
		if !strings.Contains(s, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if strings.Index(s, "base —") > strings.Index(s, "solana —") {
		t.Error("chains not sorted by name")
	}
}

func TestPushDashboard_SendsAuthAndBody(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClient(config.GrafanaConfig{URL: srv.URL + "/", APIKey: "secret"})
	if err := c.PushDashboard(chains()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret" || gotPath != "/api/dashboards/db" || gotBody == nil {
		t.Errorf("auth=%q path=%q body=%v", gotAuth, gotPath, gotBody)
	}
}

func TestPushDashboard_NoopWithoutConfig(t *testing.T) {
	if err := NewClient(config.GrafanaConfig{}).PushDashboard(chains()); err != nil {
		t.Errorf("unconfigured push should be a no-op, got %v", err)
	}
	if err := NewClient(config.GrafanaConfig{URL: "http://x"}).PushDashboard(chains()); err != nil {
		t.Errorf("missing api key should be a no-op, got %v", err)
	}
}

func TestPushDashboard_APIErrorSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid key"))
	}))
	defer srv.Close()

	err := NewClient(config.GrafanaConfig{URL: srv.URL, APIKey: "k"}).PushDashboard(chains())
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid key") {
		t.Errorf("err = %v", err)
	}
}
