package loki

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type Writer struct {
	job       string
	url       string
	labels    string
	client    *http.Client
	queue     []entry
	mu        sync.Mutex
	stop      chan struct{}
	flushDone chan struct{}
	closeOnce sync.Once
}

type entry struct {
	line      string
	timestamp time.Time
}

type pushRequest struct {
	Streams []stream `json:"streams"`
}

type stream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

func NewWriter(url, jobName string) *Writer {
	if url == "" {
		return nil
	}

	hostname, _ := os.Hostname()

	w := &Writer{
		job:       jobName,
		url:       strings.TrimRight(url, "/"),
		labels:    fmt.Sprintf(`{"job":"%s","hostname":"%s"}`, jobName, hostname),
		client:    &http.Client{Timeout: 5 * time.Second},
		stop:      make(chan struct{}),
		flushDone: make(chan struct{}),
	}

	go w.flushLoop()

	return w
}

func (w *Writer) Write(p []byte) (n int, err error) {
	line := strings.TrimRight(string(p), "\n")
	if line == "" {
		return len(p), nil
	}

	w.mu.Lock()
	w.queue = append(w.queue, entry{
		line:      line,
		timestamp: time.Now(),
	})
	w.mu.Unlock()

	return len(p), nil
}

func (w *Writer) flushLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	defer close(w.flushDone)

	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
			w.flush()
		}
	}
}

func (w *Writer) flush() {
	w.mu.Lock()
	if len(w.queue) == 0 {
		w.mu.Unlock()
		return
	}
	batch := w.queue
	w.queue = nil
	w.mu.Unlock()

	values := make([][]string, len(batch))
	for i, e := range batch {
		values[i] = []string{
			fmt.Sprintf("%d", e.timestamp.UnixNano()),
			e.line,
		}
	}

	hostname, _ := os.Hostname()
	req := pushRequest{
		Streams: []stream{{
			Stream: map[string]string{
				"job":      w.job,
				"hostname": hostname,
			},
			Values: values,
		}},
	}

	body, err := json.Marshal(req)
	if err != nil {
		return
	}

	resp, err := w.client.Post(
		w.url+"/loki/api/v1/push",
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		return
	}
	resp.Body.Close()
}

// Close stops the background loop and flushes anything still queued.
// It is safe to call more than once.
func (w *Writer) Close() {
	w.closeOnce.Do(func() { close(w.stop) })
	<-w.flushDone
	w.flush()
}
