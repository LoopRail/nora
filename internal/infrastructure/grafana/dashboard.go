package grafana

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/infrastructure/logger"
)

type Client struct {
	url    string
	apiKey string
	http   *http.Client
}

func NewClient(cfg config.GrafanaConfig) *Client {
	return &Client{
		url:    strings.TrimRight(cfg.URL, "/"),
		apiKey: cfg.APIKey,
		http:   &http.Client{},
	}
}

func (c *Client) PushDashboard(chains map[string]config.ChainConfig) error {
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

func buildDashboard(chains map[string]config.ChainConfig) map[string]any {
	type chainInfo struct {
		Name string
		Type string // "evm" or "svm"
	}
	var ordered []chainInfo
	for name, ch := range chains {
		ordered = append(ordered, chainInfo{Name: name, Type: string(ch.NetworkType)})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })

	var panels []map[string]any
	y := 0

	// Row 1: All logs (full width)
	panels = append(panels, map[string]any{
		"title":   "All Indexer Logs",
		"type":    "logs",
		"gridPos": map[string]any{"h": 8, "w": 24, "x": 0, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets": []map[string]any{{"refId": "A", "expr": "{job=\"nora-indexer\"}"}},
		"options": map[string]any{
			"showTime": true, "showLabels": true, "wrapLogMessage": true,
			"enableLogDetails": true, "sortOrder": "Descending", "dedupStrategy": "none",
		},
	})
	y += 8

	// Row 2: Per-chain transfer detected + confirmed (2 panels per chain, side by side)
	for i, ch := range ordered {
		col := (i % 2) * 12
		if i%2 == 0 && i > 0 {
			y += 8
		}
		panels = append(panels, map[string]any{
			"title":   fmt.Sprintf("%s - Transfers Detected", ch.Name),
			"type":    "logs",
			"gridPos": map[string]any{"h": 6, "w": 12, "x": col, "y": y},
			"datasource": map[string]any{"type": "loki", "uid": "loki"},
			"targets": []map[string]any{{
				"refId": "A",
				"expr":  fmt.Sprintf("{job=\"nora-indexer\"} | json | chain=\"%s\" | event=\"transfer_detected\"", ch.Name),
			}},
			"options": map[string]any{
				"showTime": true, "showLabels": true, "wrapLogMessage": true,
				"enableLogDetails": true, "sortOrder": "Descending",
			},
		})
		panels = append(panels, map[string]any{
			"title":   fmt.Sprintf("%s - Transfers Confirmed", ch.Name),
			"type":    "logs",
			"gridPos": map[string]any{"h": 6, "w": 12, "x": col, "y": y + 6},
			"datasource": map[string]any{"type": "loki", "uid": "loki"},
			"targets": []map[string]any{{
				"refId": "A",
				"expr":  fmt.Sprintf("{job=\"nora-indexer\"} | json | chain=\"%s\" | event=\"transfer_confirmed\"", ch.Name),
			}},
			"options": map[string]any{
				"showTime": true, "showLabels": true, "wrapLogMessage": true,
				"enableLogDetails": true, "sortOrder": "Descending",
			},
		})
	}
	if len(ordered)%2 != 0 {
		y += 14
	} else if len(ordered) > 0 {
		y += 8
	}

	// Row 3: Errors (full width)
	panels = append(panels, map[string]any{
		"title":   "Errors",
		"type":    "logs",
		"gridPos": map[string]any{"h": 6, "w": 24, "x": 0, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets": []map[string]any{{
			"refId": "A",
			"expr":  "{job=\"nora-indexer\"} | json | level=\"ERROR\"",
		}},
		"options": map[string]any{
			"showTime": true, "showLabels": true, "wrapLogMessage": true,
			"enableLogDetails": true, "sortOrder": "Descending",
		},
	})
	y += 6

	// Row 4: Reorgs (half) + poll scan rate per chain (half)
	panels = append(panels, map[string]any{
		"title":   "Reorgs Detected",
		"type":    "logs",
		"gridPos": map[string]any{"h": 6, "w": 12, "x": 0, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets": []map[string]any{{
			"refId": "A",
			"expr":  "{job=\"nora-indexer\"} | json | event=\"reorg_detected\"",
		}},
		"options": map[string]any{
			"showTime": true, "showLabels": true, "wrapLogMessage": true,
			"enableLogDetails": true, "sortOrder": "Descending",
		},
	})

	// Poll scan rate timeseries (one target per chain)
	var scanTargets []map[string]any
	for _, ch := range ordered {
		scanTargets = append(scanTargets, map[string]any{
			"refId":        ch.Name,
			"expr":         fmt.Sprintf("sum(count_over_time({job=\"nora-indexer\"} | json | chain=\"%s\" | event=\"poll_scan\" [1m]))", ch.Name),
			"legendFormat": ch.Name,
		})
	}
	panels = append(panels, map[string]any{
		"title":   "Poll Scan Rate (per chain)",
		"type":    "timeseries",
		"gridPos": map[string]any{"h": 6, "w": 12, "x": 12, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets":    scanTargets,
		"fieldConfig": map[string]any{
			"defaults": map[string]any{
				"custom": map[string]any{"drawStyle": "line", "lineWidth": 2, "fillOpacity": 10},
			},
			"overrides": []any{},
		},
	})
	y += 6

	// Row 5: Transfer rate timeseries (per chain)
	var transferTargets []map[string]any
	for _, ch := range ordered {
		transferTargets = append(transferTargets, map[string]any{
			"refId":        ch.Name,
			"expr":         fmt.Sprintf("sum(count_over_time({job=\"nora-indexer\"} | json | chain=\"%s\" | event=\"transfer_detected\" [5m]))", ch.Name),
			"legendFormat": ch.Name,
		})
	}
	panels = append(panels, map[string]any{
		"title":   "Transfer Rate (per chain, 5m window)",
		"type":    "timeseries",
		"gridPos": map[string]any{"h": 8, "w": 24, "x": 0, "y": y},
		"datasource": map[string]any{"type": "loki", "uid": "loki"},
		"targets":    transferTargets,
		"fieldConfig": map[string]any{
			"defaults": map[string]any{
				"custom": map[string]any{"drawStyle": "line", "lineWidth": 2, "fillOpacity": 10},
			},
			"overrides": []any{},
		},
	})

	return map[string]any{
		"dashboard": map[string]any{
			"uid":             "nora-indexer",
			"title":           "Nora Indexer",
			"tags":            []string{"nora", "indexer"},
			"schemaVersion":   39,
			"editable":        true,
			"graphTooltip":    1,
			"panels":          panels,
			"time":            map[string]any{"from": "now-1h", "to": "now"},
			"templating":      map[string]any{"list": []any{}},
			"annotations":     map[string]any{"list": []any{}},
		},
		"overwrite": true,
	}
}
