package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Jos3Vitor34/blitz-k8s/internal/httpapi"
	"github.com/Jos3Vitor34/blitz-k8s/internal/simulator"
	"github.com/Jos3Vitor34/blitz-k8s/internal/telemetry"
)

// testServer wires the real API handler to a loopback listener. started is
// closed as soon as a simulate request reaches the handler, so a test knows a
// request is in flight before it triggers the shutdown.
type testServer struct {
	srv     *http.Server
	ln      net.Listener
	ready   *atomic.Bool
	baseURL string
	started chan struct{}
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()

	engine, err := simulator.NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}
	ready := &atomic.Bool{}
	ready.Store(true)

	api := httpapi.NewHandler(httpapi.Config{
		AppVersion: "v1-stable",
		Engine:     engine,
		Metrics:    telemetry.NewMetrics(),
		Ready:      ready,
	})

	started := make(chan struct{})
	var once atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/simulate" && once.CompareAndSwap(false, true) {
			close(started)
		}
		api.ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	t.Cleanup(func() { _ = srv.Close() })

	return &testServer{
		srv:     srv,
		ln:      ln,
		ready:   ready,
		baseURL: "http://" + ln.Addr().String(),
		started: started,
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

// newClient opens a fresh connection per request, like a new client would
// after kube-proxy has picked this pod.
func newClient() *http.Client {
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
}

type result struct {
	status int
	err    error
}

// postSimulate sends one simulate request that sleeps chaosMS milliseconds.
func postSimulate(client *http.Client, baseURL string, chaosMS int) <-chan result {
	out := make(chan result, 1)
	go func() {
		body := strings.NewReader(`{"simulations":1,"chaos_ms":` + strconv.Itoa(chaosMS) + `}`)
		resp, err := client.Post(baseURL+"/api/v1/simulate", "application/json", body)
		if err != nil {
			out <- result{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		out <- result{status: resp.StatusCode}
	}()
	return out
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// TestServeGracefulShutdownSequence checks SPEC.md acceptance criterion 3:
// on the signal, /readyz flips to 503 at once, the server keeps serving for the
// drain delay, and an in-flight request still completes before serve returns.
func TestServeGracefulShutdownSequence(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	timings := shutdownTimings{drainDelay: 300 * time.Millisecond, shutdownTimeout: 5 * time.Second}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, discardLogger(), ts.srv, ts.ln, ts.ready, timings) }()

	client := newClient()

	// Still running when Shutdown starts: it outlasts the drain delay.
	inflight := postSimulate(client, ts.baseURL, 700)
	select {
	case <-ts.started:
	case <-time.After(5 * time.Second):
		t.Fatal("simulate request never reached the handler")
	}

	signalled := time.Now()
	cancel()

	if !waitFor(t, 100*time.Millisecond, func() bool { return !ts.ready.Load() }) {
		t.Fatal("readiness still true 100ms after the shutdown signal")
	}

	// During the drain window the server still accepts new connections and
	// reports 503 so the readiness probe takes the pod out of the Service.
	resp, err := client.Get(ts.baseURL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz during drain: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz during drain = %d, want 503", resp.StatusCode)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve() = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after shutdown")
	}
	if elapsed := time.Since(signalled); elapsed < timings.drainDelay {
		t.Fatalf("serve returned %v after the signal, before the %v drain delay", elapsed, timings.drainDelay)
	}

	select {
	case r := <-inflight:
		if r.err != nil {
			t.Fatalf("in-flight request failed: %v", r.err)
		}
		if r.status != http.StatusOK {
			t.Fatalf("in-flight request status = %d, want 200", r.status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request never completed")
	}
}

// TestServeKeepsServingDuringDrainDelay checks that, with nothing in flight,
// serve still waits out the drain delay and accepts new connections meanwhile:
// closing the listener early would refuse traffic kube-proxy still routes here.
func TestServeKeepsServingDuringDrainDelay(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	timings := shutdownTimings{drainDelay: 400 * time.Millisecond, shutdownTimeout: 5 * time.Second}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, discardLogger(), ts.srv, ts.ln, ts.ready, timings) }()

	client := newClient()
	if !waitFor(t, 2*time.Second, func() bool {
		resp, err := client.Get(ts.baseURL + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return true
	}) {
		t.Fatal("server never became reachable")
	}

	signalled := time.Now()
	cancel()
	time.Sleep(timings.drainDelay / 2)

	resp, err := client.Get(ts.baseURL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz halfway through the drain delay: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz halfway through the drain delay = %d, want 503", resp.StatusCode)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve() = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after shutdown")
	}
	if elapsed := time.Since(signalled); elapsed < timings.drainDelay {
		t.Fatalf("serve returned %v after the signal, before the %v drain delay", elapsed, timings.drainDelay)
	}
}

// TestServeShutdownTimeout checks that a request outlasting the shutdown
// timeout makes serve fail instead of hanging.
func TestServeShutdownTimeout(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	timings := shutdownTimings{drainDelay: 0, shutdownTimeout: 100 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, discardLogger(), ts.srv, ts.ln, ts.ready, timings) }()

	_ = postSimulate(newClient(), ts.baseURL, 3000)
	select {
	case <-ts.started:
	case <-time.After(5 * time.Second):
		t.Fatal("simulate request never reached the handler")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("serve() = %v, want an error wrapping context.DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the shutdown timeout")
	}
}

// TestServeListenerError checks that a server that cannot serve returns the
// error without waiting for a signal.
func TestServeListenerError(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	_ = ts.ln.Close()

	err := serve(context.Background(), discardLogger(), ts.srv, ts.ln, ts.ready, shutdownTimings{})
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("serve() = %v, want a listener error", err)
	}
}

func TestEnvOrDefault(t *testing.T) {
	t.Setenv("BLITZ_TEST_SET", "  v2-canary ")
	t.Setenv("BLITZ_TEST_BLANK", "   ")

	if got := envOrDefault("BLITZ_TEST_SET", "x"); got != "v2-canary" {
		t.Errorf("envOrDefault(set) = %q, want %q", got, "v2-canary")
	}
	if got := envOrDefault("BLITZ_TEST_BLANK", "fallback"); got != "fallback" {
		t.Errorf("envOrDefault(blank) = %q, want %q", got, "fallback")
	}
	if got := envOrDefault("BLITZ_TEST_UNSET_VARIABLE", "fallback"); got != "fallback" {
		t.Errorf("envOrDefault(unset) = %q, want %q", got, "fallback")
	}
}

func TestParseLogLevel(t *testing.T) {
	t.Parallel()

	cases := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		" WARN ":  slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"info":    slog.LevelInfo,
		"":        slog.LevelInfo,
		"verbose": slog.LevelInfo,
	}
	for raw, want := range cases {
		if got := parseLogLevel(raw); got != want {
			t.Errorf("parseLogLevel(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestParseIntEnv(t *testing.T) {
	t.Setenv("BLITZ_TEST_INT", " 8 ")
	t.Setenv("BLITZ_TEST_BAD", "eight")

	if got, err := parseIntEnv("BLITZ_TEST_INT", 0); err != nil || got != 8 {
		t.Errorf("parseIntEnv(valid) = %d, %v; want 8, nil", got, err)
	}
	if got, err := parseIntEnv("BLITZ_TEST_UNSET_VARIABLE", 3); err != nil || got != 3 {
		t.Errorf("parseIntEnv(unset) = %d, %v; want 3, nil", got, err)
	}
	if got, err := parseIntEnv("BLITZ_TEST_BAD", 3); err == nil || got != 3 {
		t.Errorf("parseIntEnv(invalid) = %d, %v; want 3 and an error", got, err)
	}
}
