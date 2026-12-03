// Package ledgertest is a small in-memory stand-in for the Blnk server, for tests. It keeps
// the one behaviour crediting depends on: a reference can be used once.
package ledgertest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Txn is a transaction as the server received it.
type Txn struct {
	ID            string
	Reference     string
	Source        string
	Destination   string
	Currency      string
	PreciseAmount string
	Precision     int64
	SkipQueue     bool
	Status        string
	MetaData      map[string]any
}

// Server is the fake. Set Status or FailNext before calling the code under test.
type Server struct {
	URL string

	mu   sync.Mutex
	txns []Txn
	byID map[string]int
	// Status is what newly recorded transactions report; empty means APPLIED.
	status string
	// failNext makes the next n POSTs return a 503.
	failNext int
	// loseReply records the transaction but answers 503, as a dropped connection would.
	loseReply int
}

func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{byID: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// SetStatus sets the status new transactions report (e.g. "REJECTED").
func (s *Server) SetStatus(st string) { s.mu.Lock(); s.status = st; s.mu.Unlock() }

// FailNext makes the next n transaction requests fail with 503 without recording anything.
func (s *Server) FailNext(n int) { s.mu.Lock(); s.failNext = n; s.mu.Unlock() }

// LoseNextReplies records the next n transactions but answers with 503.
func (s *Server) LoseNextReplies(n int) { s.mu.Lock(); s.loseReply = n; s.mu.Unlock() }

// Transactions returns what has been recorded, in order.
func (s *Server) Transactions() []Txn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Txn(nil), s.txns...)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/transactions":
		if s.failNext > 0 {
			s.failNext--
			reply(http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
			return
		}
		var in struct {
			PreciseAmount json.Number    `json:"precise_amount"`
			Precision     int64          `json:"precision"`
			Reference     string         `json:"reference"`
			Currency      string         `json:"currency"`
			Source        string         `json:"source"`
			Destination   string         `json:"destination"`
			SkipQueue     bool           `json:"skip_queue"`
			MetaData      map[string]any `json:"meta_data"`
		}
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&in); err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if _, dup := s.byID[in.Reference]; dup {
			reply(http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("transaction validation failed: reference %s has already been used", in.Reference)})
			return
		}
		st := s.status
		if st == "" {
			st = "APPLIED"
		}
		tx := Txn{ID: fmt.Sprintf("txn_%d", len(s.txns)+1), Reference: in.Reference, Source: in.Source, Destination: in.Destination,
			Currency: in.Currency, PreciseAmount: in.PreciseAmount.String(), Precision: in.Precision, SkipQueue: in.SkipQueue, Status: st, MetaData: in.MetaData}
		s.byID[in.Reference] = len(s.txns)
		s.txns = append(s.txns, tx)
		if s.loseReply > 0 {
			s.loseReply--
			reply(http.StatusServiceUnavailable, map[string]string{"error": "connection lost"})
			return
		}
		reply(http.StatusCreated, wire(tx))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/transactions/reference/"):
		i, ok := s.byID[strings.TrimPrefix(r.URL.Path, "/transactions/reference/")]
		if !ok {
			reply(http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		reply(http.StatusOK, wire(s.txns[i]))
	default:
		reply(http.StatusNotFound, map[string]string{"error": "unexpected " + r.Method + " " + r.URL.Path})
	}
}

func wire(t Txn) map[string]any {
	return map[string]any{"transaction_id": t.ID, "reference": t.Reference, "status": t.Status, "source": t.Source,
		"destination": t.Destination, "currency": t.Currency, "precise_amount": json.Number(t.PreciseAmount), "precision": t.Precision}
}
