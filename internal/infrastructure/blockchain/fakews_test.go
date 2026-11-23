package blockchain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type wsRequest struct {
	ID     json.RawMessage
	Method string
	Params []json.RawMessage
	Conn   int // index of the connection it arrived on
}

// fakeWS is a scriptable WebSocket JSON-RPC server. Subscribe/unsubscribe
// handling is protocol specific, so it is supplied as a callback.
type fakeWS struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	conns    []*wsConn
	requests []wsRequest
	handler  func(c *wsConn, req wsRequest)
}

type wsConn struct {
	idx  int
	ws   *websocket.Conn
	wmu  sync.Mutex
	smu  sync.Mutex
	subs map[string]string // subscription id -> label (e.g. watched ATA)
}

func (c *wsConn) addSub(id, label string) {
	c.smu.Lock()
	defer c.smu.Unlock()
	c.subs[id] = label
}

func (c *wsConn) subIDs() map[string]string {
	c.smu.Lock()
	defer c.smu.Unlock()
	out := make(map[string]string, len(c.subs))
	for k, v := range c.subs {
		out[k] = v
	}
	return out
}

func (c *wsConn) write(v any) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.ws.WriteJSON(v)
}

func newFakeWS(t *testing.T, handler func(c *wsConn, req wsRequest)) *fakeWS {
	t.Helper()
	f := &fakeWS{t: t, handler: handler}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		c := &wsConn{idx: len(f.conns), ws: conn, subs: map[string]string{}}
		f.conns = append(f.conns, c)
		f.mu.Unlock()

		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var raw struct {
				ID     json.RawMessage   `json:"id"`
				Method string            `json:"method"`
				Params []json.RawMessage `json:"params"`
			}
			if json.Unmarshal(msg, &raw) != nil {
				continue
			}
			req := wsRequest{ID: raw.ID, Method: raw.Method, Params: raw.Params, Conn: c.idx}
			f.mu.Lock()
			f.requests = append(f.requests, req)
			f.mu.Unlock()
			f.handler(c, req)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWS) URL() string { return "ws" + strings.TrimPrefix(f.srv.URL, "http") }

func (f *fakeWS) conn(i int) *wsConn {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < len(f.conns) {
		return f.conns[i]
	}
	return nil
}

// drop closes connection i from the server side.
func (f *fakeWS) drop(i int) {
	if c := f.conn(i); c != nil {
		_ = c.ws.Close()
	}
}

func (f *fakeWS) requestsFor(method string) []wsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []wsRequest
	for _, r := range f.requests {
		if r.Method == method {
			out = append(out, r)
		}
	}
	return out
}

// waitFor polls cond until it is true or the deadline passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fastReconnect(t *testing.T) {
	t.Helper()
	oldB, oldH := wsInitialBackoff, wsHealthyAfter
	wsInitialBackoff = 10 * time.Millisecond
	t.Cleanup(func() { wsInitialBackoff, wsHealthyAfter = oldB, oldH })
}
