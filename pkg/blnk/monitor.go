package blnk

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// BalanceMonitorService manages balance monitors (alerts on balance conditions).
type BalanceMonitorService struct{ c *Client }

// Condition triggers when Field <Operator> Value. Value is in major units and
// Precision converts it to minor units.
type Condition struct {
	Field        string  `json:"field"`    // balance, inflight_balance, credit_balance, ...
	Operator     string  `json:"operator"` // >, <, >=, <=, =, !=
	Value        float64 `json:"value"`
	Precision    int64   `json:"precision"`
	PreciseValue float64 `json:"precise_value,omitempty"`
}

type CreateBalanceMonitorRequest struct {
	BalanceID   string    `json:"balance_id"`
	Condition   Condition `json:"condition"`
	Description string    `json:"description,omitempty"`
	// Trigger is "edge" (fire when the condition becomes true) or "level" (fire while true).
	Trigger string `json:"trigger,omitempty"`
}

type BalanceMonitor struct {
	MonitorID      string    `json:"monitor_id"`
	BalanceID      string    `json:"balance_id"`
	Condition      Condition `json:"condition"`
	Description    string    `json:"description"`
	Trigger        string    `json:"trigger"`
	ConditionState *bool     `json:"condition_state,omitempty"`
	CreatedAt      Time      `json:"created_at"`
}

var monitorOperators = map[string]bool{">": true, "<": true, ">=": true, "<=": true, "=": true, "!=": true}

func (s *BalanceMonitorService) Create(ctx context.Context, req CreateBalanceMonitorRequest) (*BalanceMonitor, error) {
	if strings.TrimSpace(req.BalanceID) == "" {
		return nil, fmt.Errorf("%w: balance_id is required", ErrInvalidRequest)
	}
	if !monitorOperators[req.Condition.Operator] {
		return nil, fmt.Errorf("%w: unsupported operator %q", ErrInvalidRequest, req.Condition.Operator)
	}
	if req.Condition.Field == "" {
		return nil, fmt.Errorf("%w: condition field is required", ErrInvalidRequest)
	}
	if req.Condition.Precision <= 0 {
		return nil, fmt.Errorf("%w: condition precision must be positive", ErrInvalidRequest)
	}
	var out BalanceMonitor
	if err := s.c.do(ctx, http.MethodPost, "/balance-monitors", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *BalanceMonitorService) Get(ctx context.Context, monitorID string) (*BalanceMonitor, error) {
	id, err := pathID("monitor", monitorID)
	if err != nil {
		return nil, err
	}
	var out BalanceMonitor
	if err := s.c.do(ctx, http.MethodGet, "/balance-monitors/"+id, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
