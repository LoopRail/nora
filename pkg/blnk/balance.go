package blnk

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
)

// BalanceService manages balances (the accounts money is recorded against).
type BalanceService struct{ c *Client }

type CreateBalanceRequest struct {
	LedgerID   string `json:"ledger_id"`
	Currency   string `json:"currency"`
	IdentityID string `json:"identity_id,omitempty"`
	// Indicator is a unique alias such as "@treasury". Blnk requires it to start
	// with "@" and to be used with the general ledger (Core 0.15.3+).
	Indicator string         `json:"indicator,omitempty"`
	MetaData  map[string]any `json:"meta_data,omitempty"`
}

// Balance holds every amount as an integer in minor units. Blnk does not
// return the precision on balances; use the one you recorded transactions with.
type Balance struct {
	BalanceID             string         `json:"balance_id"`
	LedgerID              string         `json:"ledger_id"`
	IdentityID            string         `json:"identity_id"`
	Indicator             string         `json:"indicator"`
	Currency              string         `json:"currency"`
	Balance               *big.Int       `json:"balance"`
	InflightBalance       *big.Int       `json:"inflight_balance"`
	CreditBalance         *big.Int       `json:"credit_balance"`
	InflightCreditBalance *big.Int       `json:"inflight_credit_balance"`
	DebitBalance          *big.Int       `json:"debit_balance"`
	InflightDebitBalance  *big.Int       `json:"inflight_debit_balance"`
	QueuedCreditBalance   *big.Int       `json:"queued_credit_balance,omitempty"`
	QueuedDebitBalance    *big.Int       `json:"queued_debit_balance,omitempty"`
	CreatedAt             Time           `json:"created_at"`
	InflightExpiresAt     Time           `json:"inflight_expires_at"`
	MetaData              map[string]any `json:"meta_data,omitempty"`
}

func (s *BalanceService) Create(ctx context.Context, req CreateBalanceRequest) (*Balance, error) {
	if strings.TrimSpace(req.LedgerID) == "" {
		return nil, fmt.Errorf("%w: ledger_id is required", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Currency) == "" {
		return nil, fmt.Errorf("%w: currency is required", ErrInvalidRequest)
	}
	if req.Indicator != "" && !strings.HasPrefix(req.Indicator, "@") {
		return nil, fmt.Errorf("%w: indicator must start with @", ErrInvalidRequest)
	}
	var out Balance
	if err := s.c.do(ctx, http.MethodPost, "/balances", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get fetches a balance. With withQueued, queued (not yet applied) transactions are included.
func (s *BalanceService) Get(ctx context.Context, balanceID string, withQueued bool) (*Balance, error) {
	id, err := pathID("balance", balanceID)
	if err != nil {
		return nil, err
	}
	var q url.Values
	if withQueued {
		q = url.Values{"with_queued": {"true"}}
	}
	var out Balance
	if err := s.c.do(ctx, http.MethodGet, "/balances/"+id, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetByIndicator fetches a balance by its @indicator and currency (Core 0.10.3+).
func (s *BalanceService) GetByIndicator(ctx context.Context, indicator, currency string) (*Balance, error) {
	ind, err := pathID("indicator", indicator)
	if err != nil {
		return nil, err
	}
	cur, err := pathID("currency", currency)
	if err != nil {
		return nil, err
	}
	var out Balance
	if err := s.c.do(ctx, http.MethodGet, "/balances/indicator/"+ind+"/currency/"+cur, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
