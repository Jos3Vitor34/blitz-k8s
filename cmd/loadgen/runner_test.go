package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig(url string) Config {
	cfg := defaultConfig()
	cfg.URL = url
	cfg.RPS = 400
	cfg.Duration = 300 * time.Millisecond
	cfg.Concurrency = 4
	cfg.Simulations = 123
	cfg.Timeout = 2 * time.Second
	return cfg
}

func TestRunReportsCanarySplit(t *testing.T) {
	t.Parallel()

	var (
		served   atomic.Int64
		badInput atomic.Int64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p simulatePayload
		if r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/json" ||
			json.NewDecoder(r.Body).Decode(&p) != nil ||
			p.Simulations != 123 || p.UpsetFactor != 0.15 {
			badInput.Add(1)
		}
		// Every 10th request is served by the canary: a deterministic 90/10 split.
		version := "v1-stable"
		if served.Add(1)%10 == 0 {
			version = "v2-canary"
		}
		w.Header().Set("X-App-Version", version)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	report, err := Run(context.Background(), testConfig(srv.URL))
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}

	if badInput.Load() != 0 {
		t.Fatalf("%d requests had an unexpected method, header, or payload", badInput.Load())
	}
	total := int(served.Load())
	if report.Total != total || total == 0 {
		t.Fatalf("report.Total = %d, server saw %d", report.Total, total)
	}
	if report.Success != total || report.Errors() != 0 {
		t.Fatalf("expected all requests to succeed: %+v", report)
	}

	counts := map[string]int{}
	for _, v := range report.Versions {
		counts[v.Version] = v.Count
	}
	if want := total / 10; counts["v2-canary"] != want || counts["v1-stable"] != total-want {
		t.Fatalf("version counts = %v, want v2-canary=%d of %d", counts, want, total)
	}

	// 400 rps for 300 ms with a burst of 4 allows at most ~124 requests.
	if maxReq := int(400*0.3) + 4 + 1; total > maxReq {
		t.Fatalf("rate limiter exceeded: %d requests, max %d", total, maxReq)
	}
}

func TestRunCountsServerErrors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-App-Version", "v2-canary")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	report, err := Run(context.Background(), testConfig(srv.URL))
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if report.Total == 0 || report.ServerErrors != report.Total || report.Success != 0 {
		t.Fatalf("expected only 5xx responses: %+v", report)
	}
	if report.ErrorRate() != 100 {
		t.Fatalf("ErrorRate() = %v, want 100", report.ErrorRate())
	}
}

func TestRunCountsTransportErrors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens on url anymore: every dial fails

	cfg := testConfig(url)
	cfg.RPS = 50
	report, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if report.Total == 0 || report.TransportErrors != report.Total {
		t.Fatalf("expected only transport errors: %+v", report)
	}
	if report.FirstError == "" || len(report.Versions) != 0 {
		t.Fatalf("expected an error sample and no versions: %+v", report)
	}
}

func TestRunStopsPromptlyWhenCanceled(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := testConfig(srv.URL)
	cfg.Duration = time.Minute
	cfg.Timeout = time.Minute

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	report, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run() took %s after cancellation", elapsed)
	}
	// Requests aborted by the caller are not failures of the target.
	if report.TransportErrors != 0 {
		t.Fatalf("canceled requests must not be counted as errors: %+v", report)
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	t.Parallel()

	cfg := defaultConfig()
	cfg.RPS = 0
	if _, err := Run(context.Background(), cfg); err == nil {
		t.Fatal("Run() with rps=0 must fail")
	}
}

func TestParseFlags(t *testing.T) {
	t.Parallel()

	t.Run("defaults match SPEC", func(t *testing.T) {
		t.Parallel()
		cfg, err := parseFlags(nil, io.Discard)
		if err != nil {
			t.Fatalf("parseFlags(): %v", err)
		}
		if cfg != defaultConfig() {
			t.Fatalf("defaults = %+v", cfg)
		}
	})

	t.Run("overrides", func(t *testing.T) {
		t.Parallel()
		cfg, err := parseFlags([]string{
			"--url", "https://blitz.example/api/v1/simulate",
			"--rps", "120", "--duration", "2m", "--concurrency", "32",
			"--simulations", "5000", "--upset-factor", "0.4", "--chaos-ms", "250", "--timeout", "3s",
		}, io.Discard)
		if err != nil {
			t.Fatalf("parseFlags(): %v", err)
		}
		want := Config{
			URL: "https://blitz.example/api/v1/simulate", RPS: 120, Duration: 2 * time.Minute,
			Concurrency: 32, Simulations: 5000, UpsetFactor: 0.4, ChaosMS: 250, Timeout: 3 * time.Second,
			KeepAlive: true,
		}
		if cfg != want {
			t.Fatalf("cfg = %+v, want %+v", cfg, want)
		}
	})

	t.Run("invalid values are all reported", func(t *testing.T) {
		t.Parallel()
		_, err := parseFlags([]string{
			"--url", "ftp://x", "--rps", "-1", "--concurrency", "0",
			"--simulations", "300000", "--chaos-ms", "9999",
		}, io.Discard)
		if err == nil {
			t.Fatal("expected validation error")
		}
		for _, flagName := range []string{"--url", "--rps", "--concurrency", "--simulations", "--chaos-ms"} {
			if !strings.Contains(err.Error(), flagName) {
				t.Errorf("error %q does not mention %s", err, flagName)
			}
		}
	})

	t.Run("positional arguments are rejected", func(t *testing.T) {
		t.Parallel()
		if _, err := parseFlags([]string{"extra"}, io.Discard); err == nil {
			t.Fatal("expected error for positional argument")
		}
	})
}

func TestParseFlagsKeepAlive(t *testing.T) {
	t.Parallel()

	cfg, err := parseFlags(nil, io.Discard)
	if err != nil {
		t.Fatalf("parseFlags(): %v", err)
	}
	if !cfg.KeepAlive {
		t.Fatal("keep-alive must default to on")
	}

	cfg, err = parseFlags([]string{"--keepalive=false"}, io.Discard)
	if err != nil {
		t.Fatalf("parseFlags(--keepalive=false): %v", err)
	}
	if cfg.KeepAlive {
		t.Fatal("--keepalive=false must disable keep-alive")
	}
}

// countingServer counts the TCP connections a test server accepts.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var conns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-App-Version", "v1-stable")
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &conns
}

func TestRunWithoutKeepAliveOpensConnectionPerRequest(t *testing.T) {
	t.Parallel()

	srv, conns := countingServer(t)
	cfg := testConfig(srv.URL)
	cfg.RPS = 200
	cfg.Duration = 250 * time.Millisecond
	cfg.Concurrency = 2
	cfg.KeepAlive = false

	report, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if report.Total < 10 {
		t.Fatalf("too few requests to judge connection reuse: %d", report.Total)
	}
	if got := conns.Load(); got != int64(report.Total) {
		t.Fatalf("opened %d connections for %d requests, want one per request", got, report.Total)
	}
}

func TestRunWithKeepAliveReusesConnections(t *testing.T) {
	t.Parallel()

	srv, conns := countingServer(t)
	cfg := testConfig(srv.URL)
	cfg.RPS = 200
	cfg.Duration = 250 * time.Millisecond
	cfg.Concurrency = 2

	report, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if got := conns.Load(); got > int64(cfg.Concurrency) {
		t.Fatalf("opened %d connections for %d requests with keep-alive, want at most %d", got, report.Total, cfg.Concurrency)
	}
}
