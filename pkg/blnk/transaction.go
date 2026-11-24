package blnk

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// TransactionService records and manages transactions between balances.
type TransactionService struct{ c *Client }

// Transaction statuses reported by Blnk.
const (
	StatusQueued   = "QUEUED"
	StatusApplied  = "APPLIED"
	StatusInflight = "INFLIGHT"
	StatusVoid     = "VOID"
	StatusRejected = "REJECTED"
)

// Distribution is one leg of a split transaction. Distribution is a share such
// as "10%" or "left"; PreciseDistribution is an exact amount in minor units.
type Distribution struct {
	Identifier          string   `json:"identifier"`
	Distribution        string   `json:"distribution,omitempty"`
	PreciseDistribution *big.Int `json:"precise_distribution,omitempty"`
}

// RecordTransactionRequest moves PreciseAmount (minor units) of Currency from
// Source to Destination. Source/Destination are balance ids or @indicators.
// To split, use Sources or Destinations (not both) instead of the single field.
type RecordTransactionRequest struct {
	PreciseAmount *big.Int `json:"precise_amount"`
	// Precision is the multiplier between major and minor units (1_000_000 for 6 decimals). Default 1.
	Precision int64 `json:"precision,omitempty"`
	// Reference must be unique; it is the idempotency key for the transaction.
	Reference    string         `json:"reference"`
	Currency     string         `json:"currency"`
	Description  string         `json:"description"`
	Source       string         `json:"source,omitempty"`
	Destination  string         `json:"destination,omitempty"`
	Sources      []Distribution `json:"sources,omitempty"`
	Destinations []Distribution `json:"destinations,omitempty"`

	AllowOverdraft     bool  `json:"allow_overdraft,omitempty"`
	SkipQueue          bool  `json:"skip_queue,omitempty"`
	Inflight           bool  `json:"inflight,omitempty"`
	InflightExpiryDate *Time `json:"inflight_expiry_date,omitempty"`
	EffectiveDate      *Time `json:"effective_date,omitempty"`
	ScheduledFor       *Time `json:"scheduled_for,omitempty"`

	MetaData map[string]any `json:"meta_data,omitempty"`
}

func (r RecordTransactionRequest) validate() error {
	switch {
	case !positive(r.PreciseAmount):
		return fmt.Errorf("%w: precise_amount must be a positive integer", ErrInvalidRequest)
	case r.Precision < 0:
		return fmt.Errorf("%w: precision must not be negative", ErrInvalidRequest)
	case strings.TrimSpace(r.Reference) == "":
		return fmt.Errorf("%w: reference is required", ErrInvalidRequest)
	case strings.TrimSpace(r.Currency) == "":
		return fmt.Errorf("%w: currency is required", ErrInvalidRequest)
	case strings.TrimSpace(r.Description) == "":
		return fmt.Errorf("%w: description is required", ErrInvalidRequest)
	case len(r.Sources) > 0 && len(r.Destinations) > 0:
		return fmt.Errorf("%w: use either sources or destinations, not both", ErrInvalidRequest)
	}
	hasSource := r.Source != "" || len(r.Sources) > 0
	hasDest := r.Destination != "" || len(r.Destinations) > 0
	if !hasSource || !hasDest {
		return fmt.Errorf("%w: a source and a destination are required", ErrInvalidRequest)
	}
	return nil
}

// Transaction is a recorded transaction. Amount is exposed only as integer minor
// units and a string; the floating-point `amount` Blnk also returns is ignored.
type Transaction struct {
	TransactionID      string         `json:"transaction_id"`
	ParentTransaction  string         `json:"parent_transaction"`
	Source             string         `json:"source"`
	Destination        string         `json:"destination"`
	Reference          string         `json:"reference"`
	Currency           string         `json:"currency"`
	Description        string         `json:"description"`
	Status             string         `json:"status"`
	PreciseAmount      *big.Int       `json:"precise_amount"`
	AmountString       string         `json:"amount_string,omitempty"`
	Precision          int64          `json:"precision"`
	Hash               string         `json:"hash"`
	AllowOverdraft     bool           `json:"allow_overdraft"`
	Inflight           bool           `json:"inflight"`
	CreatedAt          Time           `json:"created_at"`
	ScheduledFor       Time           `json:"scheduled_for"`
	InflightExpiryDate Time           `json:"inflight_expiry_date"`
	InflightCommitDate Time           `json:"inflight_commit_date"`
	MetaData           map[string]any `json:"meta_data,omitempty"`
}

// Record creates a transaction. It is not retried automatically; if the
// outcome is unknown (timeout), call GetByReference, or re-send and treat
// [IsDuplicateReference] as success.
func (s *TransactionService) Record(ctx context.Context, req RecordTransactionRequest) (*Transaction, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	var out Transaction
	if err := s.c.do(ctx, http.MethodPost, "/transactions", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BulkRequest records many transactions in one call (max 10,000).
type BulkRequest struct {
	Transactions []RecordTransactionRequest `json:"transactions"`
	// Atomic applies all or none.
	Atomic    bool `json:"atomic,omitempty"`
	Inflight  bool `json:"inflight,omitempty"`
	RunAsync  bool `json:"run_async,omitempty"`
	SkipQueue bool `json:"skip_queue,omitempty"`
}

type BulkResponse struct {
	BatchID          string `json:"batch_id"`
	Status           string `json:"status"` // applied | inflight | processing
	TransactionCount int    `json:"transaction_count"`
	Message          string `json:"message,omitempty"`
}

const maxBulk = 10000

func (s *TransactionService) RecordBulk(ctx context.Context, req BulkRequest) (*BulkResponse, error) {
	if len(req.Transactions) == 0 {
		return nil, fmt.Errorf("%w: at least one transaction is required", ErrInvalidRequest)
	}
	if len(req.Transactions) > maxBulk {
		return nil, fmt.Errorf("%w: at most %d transactions per bulk request", ErrInvalidRequest, maxBulk)
	}
	seen := make(map[string]struct{}, len(req.Transactions))
	for i, t := range req.Transactions {
		if err := t.validate(); err != nil {
			return nil, fmt.Errorf("transaction %d: %w", i, err)
		}
		if _, dup := seen[t.Reference]; dup {
			return nil, fmt.Errorf("%w: transaction %d reuses reference %q", ErrInvalidRequest, i, t.Reference)
		}
		seen[t.Reference] = struct{}{}
	}
	var out BulkResponse
	if err := s.c.do(ctx, http.MethodPost, "/transactions/bulk", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *TransactionService) Get(ctx context.Context, transactionID string) (*Transaction, error) {
	id, err := pathID("transaction", transactionID)
	if err != nil {
		return nil, err
	}
	var out Transaction
	if err := s.c.do(ctx, http.MethodGet, "/transactions/"+id, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetByReference looks a transaction up by the unique reference it was recorded with.
func (s *TransactionService) GetByReference(ctx context.Context, reference string) (*Transaction, error) {
	ref, err := pathID("reference", reference)
	if err != nil {
		return nil, err
	}
	var out Transaction
	if err := s.c.do(ctx, http.MethodGet, "/transactions/reference/"+ref, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// List returns transactions, newest first. limit defaults to 20 on the server when 0.
func (s *TransactionService) List(ctx context.Context, limit, offset int) ([]Transaction, error) {
	if limit < 0 || offset < 0 {
		return nil, fmt.Errorf("%w: limit and offset must not be negative", ErrInvalidRequest)
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	var out []Transaction
	if err := s.c.do(ctx, http.MethodGet, "/transactions", q, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Refund reverses the transaction with the given id (the original, not a VOID child).
func (s *TransactionService) Refund(ctx context.Context, transactionID string) (*Transaction, error) {
	id, err := pathID("transaction", transactionID)
	if err != nil {
		return nil, err
	}
	var out Transaction
	if err := s.c.do(ctx, http.MethodPost, "/refund-transaction/"+id, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// InflightResult is the response to committing or voiding an inflight transaction.
// With skip_queue=false Blnk only queues the action (Queued is true and just
// TransactionID/Status are set); with skip_queue=true the full child transaction is returned.
type InflightResult struct {
	Transaction
	Queued bool `json:"queued"`
}

type inflightRequest struct {
	Status        string   `json:"status"`
	PreciseAmount *big.Int `json:"precise_amount,omitempty"`
	Reference     string   `json:"reference,omitempty"`
	SkipQueue     bool     `json:"skip_queue,omitempty"`
}

// InflightOptions tunes Commit/Void.
type InflightOptions struct {
	// Reference is an idempotency key for the action (Core 0.15.7+; ignored by older servers).
	Reference string
	SkipQueue bool
}

// Commit settles an inflight transaction. A nil amount commits the full amount;
// otherwise a partial commit of that many minor units.
func (s *TransactionService) Commit(ctx context.Context, transactionID string, amount *big.Int, opt InflightOptions) (*InflightResult, error) {
	if amount != nil && !positive(amount) {
		return nil, fmt.Errorf("%w: commit amount must be positive", ErrInvalidRequest)
	}
	return s.updateInflight(ctx, transactionID, inflightRequest{Status: "commit", PreciseAmount: amount, Reference: opt.Reference, SkipQueue: opt.SkipQueue})
}

// Void cancels an inflight transaction and releases the held funds.
func (s *TransactionService) Void(ctx context.Context, transactionID string, opt InflightOptions) (*InflightResult, error) {
	return s.updateInflight(ctx, transactionID, inflightRequest{Status: "void", Reference: opt.Reference, SkipQueue: opt.SkipQueue})
}

func (s *TransactionService) updateInflight(ctx context.Context, transactionID string, req inflightRequest) (*InflightResult, error) {
	id, err := pathID("transaction", transactionID)
	if err != nil {
		return nil, err
	}
	var out InflightResult
	if err := s.c.do(ctx, http.MethodPut, "/transactions/inflight/"+id, nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
