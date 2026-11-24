package grafana

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/logger"
)

type Client struct {
	url    string
	apiKey string
	http   *http.Client
}

// Options says where the Grafana API is and how to authenticate. Both fields
// empty (or the API key empty) makes PushDashboard a no-op.
type Options struct {
	URL    string
	APIKey string
}

func NewClient(opts Options) *Client {
	return &Client{
		url:    strings.TrimRight(opts.URL, "/"),
		apiKey: opts.APIKey,
		http:   &http.Client{},
	}
}

func (c *Client) PushDashboard(chains map[string]domain.Chain) error {
	if c.url == "" || c.apiKey == "" {
		return nil
	}

	dashboard := buildDashboard(chains)

	body, err := json.Marshal(dashboard)
	if err != nil {
		return fmt.Errorf("marshal dashboard: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, c.url+"/api/dashboards/db", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("push dashboard: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return fmt.Errorf("grafana API %d: %s", resp.StatusCode, string(respBody))
	}

	logger.Info("grafana dashboard pushed", "status", resp.StatusCode)
	return nil
}

func buildDashboard(chains map[string]domain.Chain) map[string]any {
	type chainInfo struct {
		Name string
		Type string
	}
	var ordered []chainInfo
	for name, ch := range chains {
		ordered = append(ordered, chainInfo{Name: name, Type: string(ch.NetworkType)})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })

	var panels []map[string]any
	y := 0

	// Row 1: All logs (full width)
	panels = append(panels, logPanel("All Indexer Logs", `{job="nora-indexer"}`, 0, y, 24, 8))
	y += 8

	// Per-chain sections
	for _, ch := range ordered {
		// Chain header row: All logs + Errors side by side
		panels = append(panels, logPanel(
			fmt.Sprintf("%s — All Logs (%s)", ch.Name, strings.ToUpper(ch.Type)),
			fmt.Sprintf(`{job="nora-indexer"} | json | chain="%s"`, ch.Name),
			0, y, 16, 8,
		))
		panels = append(panels, logPanel(
			fmt.Sprintf("%s — Errors", ch.Name),
			fmt.Sprintf(`{job="nora-indexer"} | json | chain="%s" | level="ERROR"`, ch.Name),
			16, y, 8, 8,
		))
		y += 8

		// Transfers detected + confirmed
		panels = append(panels, logPanel(
			fmt.Sprintf("%s — Transfers Detected", ch.Name),
			fmt.Sprintf(`{job="nora-indexer"} | json | chain="%s" | event="transfer_detected"`, ch.Name),
			0, y, 12, 6,
		))
		panels = append(panels, logPanel(
			fmt.Sprintf("%s — Transfers Confirmed", ch.Name),
			fmt.Sprintf(`{job="nora-indexer"} | json | chain="%s" | event="transfer_confirmed"`, ch.Name),
			12, y, 12, 6,
		))
		y += 6
	}

	// Row: Errors (full width) + Reorgs
	panels = append(panels, logPanel("Errors (All Chains)", `{job="nora-indexer"} | json | level="ERROR"`, 0, y, 12, 6))
	panels = append(panels, logPanel("Reorgs Detected", `{job="nora-indexer"} | json | event="reorg_detected"`, 12, y, 12, 6))
	y += 6

	// Timeseries: Poll scan rate per chain
	var scanTargets []map[string]any
	for _, ch := range ordered {
		scanTargets = append(scanTargets, map[string]any{
			"refId":        ch.Name,
			"expr":         fmt.Sprintf(`sum(count_over_time({job="nora-indexer"} | json | chain="%s" | event="poll_scan" [1m]))`, ch.Name),
			"legendFormat": ch.Name,
		})
	}
	panels = append(panels, map[string]any{
		"title":      "Poll Scan Rate (per chain)",
		"type":       "timeseries",
		"gridPos":    map[string]any{"h": 6, "w": 12, "x": 0, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets":    scanTargets,
		"fieldConfig": map[string]any{
			"defaults":  map[string]any{"custom": map[string]any{"drawStyle": "line", "lineWidth": 2, "fillOpacity": 10}},
			"overrides": []any{},
		},
	})

	// Timeseries: Transfer rate per chain
	var transferTargets []map[string]any
	for _, ch := range ordered {
		transferTargets = append(transferTargets, map[string]any{
			"refId":        ch.Name,
			"expr":         fmt.Sprintf(`sum(count_over_time({job="nora-indexer"} | json | chain="%s" | event="transfer_detected" [5m]))`, ch.Name),
			"legendFormat": ch.Name,
		})
	}
	panels = append(panels, map[string]any{
		"title":      "Transfer Rate (per chain)",
		"type":       "timeseries",
		"gridPos":    map[string]any{"h": 6, "w": 12, "x": 12, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets":    transferTargets,
		"fieldConfig": map[string]any{
			"defaults":  map[string]any{"custom": map[string]any{"drawStyle": "line", "lineWidth": 2, "fillOpacity": 10}},
			"overrides": []any{},
		},
	})

	return map[string]any{
		"dashboard": map[string]any{
			"uid":           "nora-indexer",
			"title":         "Nora Indexer",
			"tags":          []string{"nora", "indexer"},
			"schemaVersion": 39,
			"editable":      true,
			"graphTooltip":  1,
			"refresh":       "5s",
			"panels":        panels,
			"time":          map[string]any{"from": "now-1h", "to": "now"},
			"templating":    map[string]any{"list": []any{}},
			"annotations":   map[string]any{"list": []any{}},
		},
		"overwrite": true,
	}
}

func logPanel(title, expr string, x, y, w, h int) map[string]any {
	return map[string]any{
		"title":      title,
		"type":       "logs",
		"gridPos":    map[string]any{"h": h, "w": w, "x": x, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets":    []map[string]any{{"refId": "A", "expr": expr}},
		"options": map[string]any{
			"showTime": true, "showLabels": true, "wrapLogMessage": true,
			"enableLogDetails": true, "sortOrder": "Descending", "dedupStrategy": "none",
		},
	}
}
