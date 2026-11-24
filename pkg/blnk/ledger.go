package blnk

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// HealthStatus is the body of GET /health.
type HealthStatus struct {
	Status string `json:"status"`
}

// Healthy reports whether the status means the server is up (Blnk reports "UP").
func (h HealthStatus) Healthy() bool {
	s := strings.ToUpper(h.Status)
	return s == "UP" || s == "OK"
}

// Health calls GET /health, which needs no API key.
func (c *Client) Health(ctx context.Context) (*HealthStatus, error) {
	var out HealthStatus
	if err := c.do(ctx, http.MethodGet, "/health", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckHealth returns an error unless the server reports itself healthy.
func (c *Client) CheckHealth(ctx context.Context) error {
	h, err := c.Health(ctx)
	if err != nil {
		return err
	}
	if !h.Healthy() {
		return fmt.Errorf("blnk: server reports status %q", h.Status)
	}
	return nil
}

// UpdateMetadata merges meta_data into a ledger, balance, transaction or
// identity (POST /{id}/metadata) and returns the stored metadata.
func (c *Client) UpdateMetadata(ctx context.Context, entityID string, metaData map[string]any) (map[string]any, error) {
	id, err := pathID("entity", entityID)
	if err != nil {
		return nil, err
	}
	if len(metaData) == 0 {
		return nil, fmt.Errorf("%w: meta_data is required", ErrInvalidRequest)
	}
	var out struct {
		MetaData map[string]any `json:"meta_data"`
	}
	if err := c.do(ctx, http.MethodPost, "/"+id+"/metadata", nil, map[string]any{"meta_data": metaData}, &out); err != nil {
		return nil, err
	}
	return out.MetaData, nil
}

// --- Ledgers ------------------------------------------------------------------

// LedgerService manages ledgers (the top-level containers for balances).
type LedgerService struct{ c *Client }

type CreateLedgerRequest struct {
	Name     string         `json:"name"`
	MetaData map[string]any `json:"meta_data,omitempty"`
}

type Ledger struct {
	LedgerID  string         `json:"ledger_id"`
	Name      string         `json:"name"`
	CreatedAt Time           `json:"created_at"`
	MetaData  map[string]any `json:"meta_data,omitempty"`
}

func (s *LedgerService) Create(ctx context.Context, req CreateLedgerRequest) (*Ledger, error) {
	if strings.TrimSpace(req.Name) == "" {
		return nil, fmt.Errorf("%w: ledger name is required", ErrInvalidRequest)
	}
	var out Ledger
	if err := s.c.do(ctx, http.MethodPost, "/ledgers", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *LedgerService) Get(ctx context.Context, ledgerID string) (*Ledger, error) {
	id, err := pathID("ledger", ledgerID)
	if err != nil {
		return nil, err
	}
	var out Ledger
	if err := s.c.do(ctx, http.MethodGet, "/ledgers/"+id, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *LedgerService) List(ctx context.Context) ([]Ledger, error) {
	var out []Ledger
	if err := s.c.do(ctx, http.MethodGet, "/ledgers", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
