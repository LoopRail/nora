package loki

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type capture struct {
	mu   sync.Mutex
	reqs []pushRequest
	path string
}

func lokiServer(t *testing.T) (*httptest.Server, *capture) {
	t.Helper()
	c := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pushRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		c.mu.Lock()
		c.reqs = append(c.reqs, req)
		c.path = r.URL.Path
		c.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv, c
}

func (c *capture) lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.reqs {
		for _, s := range r.Streams {
			for _, v := range s.Values {
				out = append(out, v[1])
			}
		}
	}
	return out
}

func TestNewWriter_EmptyURLDisables(t *testing.T) {
	if w := NewWriter("", "job"); w != nil {
		t.Error("expected nil writer for empty URL")
	}
}

func TestWriter_FlushPushesBatchWithJobLabel(t *testing.T) {
	srv, c := lokiServer(t)
	w := NewWriter(srv.URL+"/", "my-job")
	defer w.Close()

	_, _ = w.Write([]byte("first\n"))
	_, _ = w.Write([]byte("second\n"))
	_, _ = w.Write([]byte("\n")) // blank lines are ignored
	w.flush()

	if got := c.lines(); len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("lines = %v", got)
	}
	if c.path != "/loki/api/v1/push" {
		t.Errorf("path = %q", c.path)
	}
	if job := c.reqs[0].Streams[0].Stream["job"]; job != "my-job" {
		t.Errorf("job label = %q, want my-job", job)
	}
}

func TestWriter_FlushWithEmptyQueueSendsNothing(t *testing.T) {
	srv, c := lokiServer(t)
	w := NewWriter(srv.URL, "j")
	defer w.Close()
	w.flush()
	if len(c.reqs) != 0 {
		t.Errorf("sent %d requests for empty queue", len(c.reqs))
	}
}

func TestWriter_CloseReturnsAndFlushesRemaining(t *testing.T) {
	srv, c := lokiServer(t)
	w := NewWriter(srv.URL, "j")
	_, _ = w.Write([]byte("last words\n"))

	done := make(chan struct{})
	go func() { w.Close(); w.Close(); close(done) }() // idempotent
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung")
	}
	if got := c.lines(); len(got) != 1 || got[0] != "last words" {
		t.Errorf("lines = %v", got)
	}
}

func TestWriter_UnreachableServerDoesNotPanic(t *testing.T) {
	w := NewWriter("http://127.0.0.1:1", "j")
	_, _ = w.Write([]byte("x\n"))
	w.Close()
}
