package terminal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"piped/internal/access"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"piped/internal/execution"
	"piped/internal/httpserver/response"
	"piped/internal/store"
)

type terminalStoreFixture struct {
	run       func() (store.Run, error)
	output    func() ([]store.OutputChunk, error)
	before    func() ([]store.OutputChunk, bool, error)
	authorize func() error
	watchers  atomic.Int32
}

func (f *terminalStoreFixture) Run(context.Context, store.Actor, string) (store.Run, error) {
	if f.run != nil {
		return f.run()
	}
	return store.Run{ID: "run", Hosts: []store.RunHost{{HostID: "host"}}}, nil
}
func (f *terminalStoreFixture) RunOutput(context.Context, store.Actor, string, string, int64) ([]store.OutputChunk, error) {
	if f.output != nil {
		return f.output()
	}
	return []store.OutputChunk{}, nil
}
func (f *terminalStoreFixture) RunOutputBefore(context.Context, store.Actor, string, string, int64, int) ([]store.OutputChunk, bool, error) {
	if f.before != nil {
		return f.before()
	}
	return []store.OutputChunk{{ID: 1, Data: []byte("saved output")}}, false, nil
}
func (f *terminalStoreFixture) Authorize(context.Context, store.Actor, string) error {
	if f.authorize != nil {
		return f.authorize()
	}
	return nil
}
func (f *terminalStoreFixture) WatchRun(string) (<-chan struct{}, func()) {
	f.watchers.Add(1)
	return make(chan struct{}), func() { f.watchers.Add(-1) }
}
func (f *terminalStoreFixture) WatchRunState(id string) (<-chan struct{}, func()) {
	return f.WatchRun(id)
}

type terminalExecutionFixture struct {
	done       chan struct{}
	input      func() error
	pending    func() ([]execution.HostKey, error)
	inputCalls atomic.Int32
}

func (f *terminalExecutionFixture) Done() <-chan struct{} { return f.done }
func (f *terminalExecutionFixture) Pending(context.Context, store.Actor, string) ([]execution.HostKey, error) {
	if f.pending != nil {
		return f.pending()
	}
	return []execution.HostKey{}, nil
}
func (f *terminalExecutionFixture) Input(context.Context, store.Actor, execution.InputRequest) error {
	f.inputCalls.Add(1)
	if f.input != nil {
		return f.input()
	}
	return nil
}
func terminalHandlerFixture() (*Handler, *terminalStoreFixture, *terminalExecutionFixture) {
	db := &terminalStoreFixture{}
	engine := &terminalExecutionFixture{done: make(chan struct{})}
	return &Handler{store: db, executions: engine, origin: "http://127.0.0.1:8080", allow: func(string, time.Time) bool { return true }}, db, engine
}
func terminalActor() store.Actor {
	return store.Actor{User: store.User{ID: 1}, Identity: access.SessionIdentity{Hash: "fixture-session"}}
}

func serveTerminalFixture(t *testing.T, h *Handler, kind string) (*websocket.Conn, <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		r.SetPathValue("run", "run")
		r.SetPathValue("host", "host")
		if err := h.Serve(w, r, terminalActor()); err != nil {
			response.WriteError(w, err, nil)
		}
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"?after=0&channel="+kind, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{h.origin}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.CloseNow()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("terminal handler did not join its reader")
		}
	})
	return conn, done
}
func terminalRead(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var message map[string]any
	if err := wsjson.Read(ctx, conn, &message); err != nil {
		t.Fatal(err)
	}
	return message
}
func terminalSend(t *testing.T, conn *websocket.Conn, message any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, conn, message); err != nil {
		t.Fatal(err)
	}
}
func expectTerminalClose(t *testing.T, conn *websocket.Conn, status websocket.StatusCode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if websocket.CloseStatus(err) != status {
		t.Fatal("terminal close lost its public contract", err)
	}
}

func TestTerminalHandshakeFailuresReleaseWatchersAndQuota(t *testing.T) {
	for _, scenario := range []string{"missing run", "connection rate", "upgrade refused"} {
		t.Run(scenario, func(t *testing.T) {
			h, db, _ := terminalHandlerFixture()
			expected := http.StatusUpgradeRequired
			if scenario == "missing run" {
				db.run = func() (store.Run, error) { return store.Run{}, store.ErrNotFound }
				expected = 404
			}
			if scenario == "connection rate" {
				h.allow = func(string, time.Time) bool { return false }
				expected = 429
			}
			req := httptest.NewRequest("GET", "http://127.0.0.1:8080/?after=0", nil)
			req.Header.Set("Origin", h.origin)
			req.SetPathValue("run", "run")
			req.SetPathValue("host", "host")
			w := httptest.NewRecorder()
			err := h.Serve(w, req, terminalActor())
			if err != nil {
				response.WriteError(w, err, nil)
			}
			if w.Code != expected || h.terminalTotal != 0 || len(h.terminalCounts) != 0 || db.watchers.Load() != 0 {
				t.Fatal("failed handshake leaked authority or quota", w.Code, h.terminalTotal, db.watchers.Load())
			}
		})
	}
}

func TestTerminalInputRevocationAndRateLimitsCannotDeliverBytes(t *testing.T) {
	for _, scenario := range []string{"rate", "revoked"} {
		t.Run(scenario, func(t *testing.T) {
			h, _, engine := terminalHandlerFixture()
			expected := websocket.StatusPolicyViolation
			if scenario == "rate" {
				h.allow = func(key string, _ time.Time) bool { return !strings.HasPrefix(key, "terminal-input:") }
			} else {
				engine.input = func() error { return store.ErrUnauthorized }
				expected = 4001
			}
			conn, _ := serveTerminalFixture(t, h, "control")
			if terminalRead(t, conn)["type"] != "state" {
				t.Fatal("missing initial state")
			}
			terminalSend(t, conn, map[string]any{"type": "input", "id": 1, "data": "private-fixture"})
			expectTerminalClose(t, conn, expected)
			want := int32(0)
			if scenario == "revoked" {
				want = 1
			}
			if engine.inputCalls.Load() != want {
				t.Fatal("terminal input bypassed admission boundary", engine.inputCalls.Load())
			}
		})
	}
}

func TestTerminalHistoryRechecksAuthorityBeforeSendingSavedBytes(t *testing.T) {
	for _, scenario := range []string{"rate", "revoked after read"} {
		t.Run(scenario, func(t *testing.T) {
			h, db, _ := terminalHandlerFixture()
			var read atomic.Bool
			db.before = func() ([]store.OutputChunk, bool, error) {
				read.Store(true)
				return []store.OutputChunk{{ID: 1, Data: []byte("private-saved-fixture")}}, false, nil
			}
			if scenario == "rate" {
				h.allow = func(key string, _ time.Time) bool { return !strings.HasPrefix(key, "terminal-history:") }
			} else {
				db.before = func() ([]store.OutputChunk, bool, error) {
					read.Store(true)
					return []store.OutputChunk{{ID: 1, Data: []byte("private-saved-fixture")}}, false, nil
				}
				db.authorize = func() error {
					if read.Load() {
						return store.ErrUnauthorized
					}
					return nil
				}
			}
			conn, _ := serveTerminalFixture(t, h, "")
			if terminalRead(t, conn)["type"] != "state" {
				t.Fatal("missing initial state")
			}
			terminalSend(t, conn, map[string]any{"type": "history", "id": 1, "before": 2})
			if scenario == "rate" {
				message := terminalRead(t, conn)
				if message["type"] != "history" || message["error"] != "Too many history requests. Try again shortly." || message["chunks"] != nil || read.Load() {
					t.Fatal("limited history returned saved bytes", message)
				}
			} else {
				expectTerminalClose(t, conn, 4001)
			}
		})
	}
}

func TestTerminalStateRechecksAuthorityAfterPendingKeyLookup(t *testing.T) {
	h, db, engine := terminalHandlerFixture()
	var pending atomic.Bool
	engine.pending = func() ([]execution.HostKey, error) {
		pending.Store(true)
		return []execution.HostKey{{Fingerprint: "private-fixture"}}, nil
	}
	db.authorize = func() error {
		if pending.Load() {
			return store.ErrUnauthorized
		}
		return nil
	}
	conn, _ := serveTerminalFixture(t, h, "control")
	expectTerminalClose(t, conn, 4001)
}

func terminalSocketPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- conn
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := <-accepted
	t.Cleanup(func() { client.CloseNow(); peer.CloseNow() })
	return peer, client
}

func TestTerminalTransportFailuresStopStreamingAndInputAcknowledgements(t *testing.T) {
	t.Run("state write", func(t *testing.T) {
		h, _, _ := terminalHandlerFixture()
		peer, _ := terminalSocketPair(t)
		peer.CloseNow()
		var after int64
		_, _, err := h.pushTerminal(context.Background(), peer, terminalActor(), "run", "host", &after, &terminalChannel{kind: "control"})
		if err == nil {
			t.Fatal("closed transport reported state delivery")
		}
	})
	t.Run("output write", func(t *testing.T) {
		h, db, _ := terminalHandlerFixture()
		peer, _ := terminalSocketPair(t)
		peer.CloseNow()
		db.output = func() ([]store.OutputChunk, error) { return []store.OutputChunk{{ID: 1, Data: []byte("fixture")}}, nil }
		var after int64
		_, _, err := h.pushTerminal(context.Background(), peer, terminalActor(), "run", "host", &after, &terminalChannel{kind: "output"})
		if err == nil {
			t.Fatal("closed transport reported output delivery")
		}
	})
	t.Run("input acknowledgement", func(t *testing.T) {
		h, _, engine := terminalHandlerFixture()
		peer, client := terminalSocketPair(t)
		engine.input = func() error { peer.CloseNow(); return nil }
		var inputs atomic.Int64
		done := make(chan struct{})
		go func() {
			h.readTerminalMessages(context.Background(), peer, terminalActor(), "run", "host", &inputs, make(chan struct{}, 1), &terminalChannel{kind: "control"})
			close(done)
		}()
		terminalSend(t, client, map[string]any{"type": "input", "id": 1, "data": "fixture"})
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("failed acknowledgement retained reader")
		}
		if inputs.Load() != 0 || engine.inputCalls.Load() != 1 {
			t.Fatal("failed acknowledgement leaked input or retried it")
		}
	})
	t.Run("cancelled stream", func(t *testing.T) {
		h, _, _ := terminalHandlerFixture()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var inputs atomic.Int64
		if err := h.streamTerminal(ctx, nil, terminalActor(), "run", "host", 0, nil, nil, &inputs, &terminalChannel{}); !errors.Is(err, context.Canceled) {
			t.Fatal("stream ignored cancellation", err)
		}
	})
}

func TestTerminalStreamStopsOnShutdownCompletionFailureAndIdlePingFailure(t *testing.T) {
	for _, scenario := range []string{"shutdown", "completion", "idle ping"} {
		t.Run(scenario, func(t *testing.T) {
			h, db, engine := terminalHandlerFixture()
			peer, _ := terminalSocketPair(t)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			var inputs atomic.Int64
			if scenario == "shutdown" {
				close(engine.done)
			} else {
				peer.CloseNow()
				if scenario == "completion" {
					db.run = func() (store.Run, error) { return store.Run{ID: "run", FinishedAt: 1}, nil }
				}
			}
			err := h.streamTerminal(ctx, peer, terminalActor(), "run", "host", 0, nil, nil, &inputs, &terminalChannel{kind: "output", acknowledged: make(chan struct{}, 1)})
			if scenario == "shutdown" {
				if err != nil {
					t.Fatal("shutdown stream failed", err)
				}
			} else if err == nil || ctx.Err() != nil {
				t.Fatal("transport failure was hidden or retained stream until deadline", scenario, err)
			}
		})
	}
}
