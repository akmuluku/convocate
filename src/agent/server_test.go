package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testServerSetup holds the test server and auth infrastructure.
type testServerSetup struct {
	srv  *Server
	mux  *http.ServeMux
	auth testAuthSetup
	proc *Process
}

// mockProcess creates a server with no real process (for handler tests)
func setupTestServer(t *testing.T) testServerSetup {
	t.Helper()
	m := NewMetrics()
	m.StdinBytes.Add(42)
	m.StdoutBytes.Add(100)

	// Process with nil cmd — handlers check IsRunning
	proc := &Process{
		metrics: m,
		done:    make(chan struct{}),
	}

	ts := newTestAuth(t)
	srv := NewServer(proc, m, ts.Auth, "test-v1", "claude-v2", "test-pod", "test-node")

	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	return testServerSetup{srv: srv, mux: mux, auth: ts, proc: proc}
}

func TestHandleHealthz(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("GET", "/healthz", nil)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var body map[string]string
	json.NewDecoder(rec.Body).Decode(&body)
	if body["status"] != "ok" {
		t.Errorf("status = %q, want %q", body["status"], "ok")
	}
}

func TestHandleReadyz_NotRunning(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("GET", "/readyz", nil)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	// Process has nil cmd → not running → 503
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestHandleMetrics(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("GET", "/metrics", nil)
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	var snap MetricsSnapshot
	if err := json.NewDecoder(rec.Body).Decode(&snap); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}

	if snap.WrapperVersion != "test-v1" {
		t.Errorf("WrapperVersion = %q, want %q", snap.WrapperVersion, "test-v1")
	}
	if snap.ClaudeCodeVersion != "claude-v2" {
		t.Errorf("ClaudeCodeVersion = %q, want %q", snap.ClaudeCodeVersion, "claude-v2")
	}
	if snap.StdinBytes != 42 {
		t.Errorf("StdinBytes = %d, want 42", snap.StdinBytes)
	}
	if snap.PodName != "test-pod" {
		t.Errorf("PodName = %q, want %q", snap.PodName, "test-pod")
	}
}

func TestHandleMetrics_NoAuth(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("GET", "/metrics", nil)
	// No Authorization header
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestHandleStdin_NoAuth(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("POST", "/stdin", strings.NewReader("hello"))
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestHandleStdin_NoPipe(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("POST", "/stdin", strings.NewReader("hello"))
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	// Process has nil stdin pipe → 500
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

func TestHandleRestart_NoAuth(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("POST", "/control/restart", nil)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestHandleSignal_InvalidBody(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("POST", "/control/signal", strings.NewReader("not json"))
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestHandleSignal_UnknownSignal(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("POST", "/control/signal", strings.NewReader(`{"signal":"SIGFOO"}`))
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()
	setup.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestParseSignal(t *testing.T) {
	tests := []struct {
		input string
		ok    bool
	}{
		{"SIGTERM", true},
		{"TERM", true},
		{"SIGINT", true},
		{"INT", true},
		{"SIGKILL", true},
		{"SIGUSR1", true},
		{"SIGUSR2", true},
		{"SIGHUP", true},
		{"SIGFOO", false},
		{"", false},
	}
	for _, tt := range tests {
		_, ok := parseSignal(tt.input)
		if ok != tt.ok {
			t.Errorf("parseSignal(%q) ok = %v, want %v", tt.input, ok, tt.ok)
		}
	}
}

// A client that does not upgrade gets Server-Sent Events, not 426. The API
// proxies this endpoint with a plain GET and does not forward upgrade headers,
// so everything arriving through the control plane is in exactly this shape.
func TestStreamFallsBackToSSE(t *testing.T) {
	for _, path := range []string{"/stdout", "/stderr"} {
		t.Run(path, func(t *testing.T) {
			setup := setupTestServer(t)

			ctx, cancel := context.WithCancel(context.Background())
			req := httptest.NewRequest("GET", path, nil).WithContext(ctx)
			setup.auth.addAuthHeaders(req)
			rec := httptest.NewRecorder()

			done := make(chan struct{})
			go func() {
				setup.mux.ServeHTTP(rec, req)
				close(done)
			}()

			// Give the handler time to write headers, then hang up the way a
			// real client does.
			time.Sleep(20 * time.Millisecond)
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not return when the client disconnected")
			}

			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
				t.Errorf("Content-Type = %q, want text/event-stream", ct)
			}
		})
	}
}

func TestRouteRegistration(t *testing.T) {
	setup := setupTestServer(t)

	// Test that all expected routes are registered by sending requests
	routes := []struct {
		method string
		path   string
	}{
		{"GET", "/healthz"},
		{"GET", "/readyz"},
		{"GET", "/metrics"},
		{"POST", "/stdin"},
		{"GET", "/stdout"},
		{"GET", "/stderr"},
		{"POST", "/control/restart"},
		{"POST", "/control/signal"},
	}

	for _, r := range routes {
		req := httptest.NewRequest(r.method, r.path, nil)
		if r.method == "POST" {
			req.Body = io.NopCloser(strings.NewReader("{}"))
		}
		// The stream routes hold the connection open by design; this test only
		// asks whether they are routed at all.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req = req.WithContext(ctx)
		setup.auth.addAuthHeaders(req)
		rec := httptest.NewRecorder()
		setup.mux.ServeHTTP(rec, req)

		// Should not be 404 (route not found)
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s returned 404 — route not registered", r.method, r.path)
		}
	}
}

func TestEnvOr(t *testing.T) {
	if got := envOr("NONEXISTENT_VAR_12345", "fallback"); got != "fallback" {
		t.Errorf("envOr = %q, want %q", got, "fallback")
	}
}

func TestFileExists_Missing(t *testing.T) {
	if fileExists("/nonexistent/path/123") {
		t.Error("fileExists should return false for missing file")
	}
}

// Ensure Metrics tracks time correctly
func TestMetrics_Uptime(t *testing.T) {
	m := NewMetrics()
	time.Sleep(10 * time.Millisecond)
	snap := m.Snapshot("v", "v", "p", "n", 0)
	if snap.UptimeSeconds < 0 {
		t.Errorf("UptimeSeconds = %d, should be >= 0", snap.UptimeSeconds)
	}
}

func TestWriteSSEChunk(t *testing.T) {
	cases := map[string]string{
		// Process output is a byte stream that may hold any number of
		// newlines; SSE is line-oriented, so each line needs its own prefix or
		// the client sees one mangled event.
		"hello\n":      "data: hello\n\n",
		"hello":        "data: hello\n\n",
		"one\ntwo\n":   "data: one\ndata: two\n\n",
		"one\ntwo":     "data: one\ndata: two\n\n",
		"trailing\n\n": "data: trailing\ndata: \n\n",
		"":             "data: \n\n",
	}
	for in, want := range cases {
		var b strings.Builder
		if err := writeSSEChunk(&b, []byte(in)); err != nil {
			t.Fatalf("writeSSEChunk(%q): %v", in, err)
		}
		if b.String() != want {
			t.Errorf("writeSSEChunk(%q) = %q, want %q", in, b.String(), want)
		}
	}
}

func TestWriteSSEChunkSurfacesWriteErrors(t *testing.T) {
	if err := writeSSEChunk(failingWriter{}, []byte("x\ny")); err == nil {
		t.Fatal("expected a write error to surface")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// Output produced by the child must reach an SSE client.
func TestStreamSSEDeliversOutput(t *testing.T) {
	setup := setupTestServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("GET", "/stdout", nil).WithContext(ctx)
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		setup.mux.ServeHTTP(rec, req)
		close(done)
	}()

	// Wait for the subscription to exist before publishing, or the fan-out
	// drops the message.
	time.Sleep(20 * time.Millisecond)
	setup.proc.subMu.RLock()
	subs := append([]chan []byte(nil), setup.proc.stdoutSubs...)
	setup.proc.subMu.RUnlock()
	for _, ch := range subs {
		ch <- []byte("hello from the loop\n")
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done

	if !strings.Contains(rec.Body.String(), "data: hello from the loop") {
		t.Fatalf("output did not reach the SSE client: %q", rec.Body.String())
	}
}

// An idle stream gets a comment frame so intermediaries do not close it.
func TestStreamSSESendsKeepalive(t *testing.T) {
	setup := setupTestServer(t)
	setup.srv.pingInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("GET", "/stdout", nil).WithContext(ctx)
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		setup.mux.ServeHTTP(rec, req)
		close(done)
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	<-done

	if !strings.Contains(rec.Body.String(), ": ping") {
		t.Fatalf("no keepalive on an idle stream: %q", rec.Body.String())
	}
}

// When the child exits there is nothing more to stream; the handler must
// return rather than hold the client open forever.
func TestStreamSSEEndsWhenProcessExits(t *testing.T) {
	setup := setupTestServer(t)

	req := httptest.NewRequest("GET", "/stdout", nil)
	setup.auth.addAuthHeaders(req)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		setup.mux.ServeHTTP(rec, req)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	close(setup.proc.done)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return when the process exited")
	}
}

// A ResponseWriter that cannot flush cannot stream.
func TestStreamSSERequiresFlusher(t *testing.T) {
	setup := setupTestServer(t)
	w := &nonFlushingWriter{ResponseWriter: httptest.NewRecorder()}
	setup.srv.streamSSE(w, httptest.NewRequest("GET", "/stdout", nil), make(chan []byte))
	if w.status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.status)
	}
}

type nonFlushingWriter struct {
	http.ResponseWriter
	status int
}

func (w *nonFlushingWriter) WriteHeader(code int) { w.status = code }
func (w *nonFlushingWriter) Write(b []byte) (int, error) {
	return len(b), nil
}
