package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Jos3Vitor34/blitz-k8s/internal/simulator"
	"github.com/Jos3Vitor34/blitz-k8s/internal/telemetry"
)

func newTestHandler(t *testing.T, version string) (http.Handler, *atomic.Bool) {
	t.Helper()

	eng, err := simulator.NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}
	ready := &atomic.Bool{}
	ready.Store(true)

	h := NewHandler(Config{
		AppVersion: version,
		Engine:     eng,
		Metrics:    telemetry.NewMetrics(),
		Ready:      ready,
	})
	return h, ready
}

func TestHealthzAndReadyzLifecycle(t *testing.T) {
	t.Parallel()

	h, ready := newTestHandler(t, "v2-canary")

	// /healthz -> 200
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-App-Version"); got != "v2-canary" {
		t.Fatalf("X-App-Version = %q, want v2-canary", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// /readyz -> 200 when ready
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz status = %d, want 200", rec.Code)
	}

	// Simulate SIGTERM readiness flip -> 503 immediately
	ready.Store(false)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz draining status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"draining"`) {
		t.Fatalf("expected draining body, got %s", rec.Body.String())
	}
}

func TestSimulateDefaultsAndCustomPayload(t *testing.T) {
	t.Parallel()

	h, _ := newTestHandler(t, "v1-stable")

	// Empty body uses defaults (10000 simulations).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/simulate", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-App-Version"); got != "v1-stable" {
		t.Fatalf("X-App-Version = %q, want v1-stable", got)
	}

	var resp simulateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Simulations != simulator.DefaultSimulations {
		t.Fatalf("simulations = %d, want %d", resp.Simulations, simulator.DefaultSimulations)
	}
	if len(resp.Results) != simulator.TeamCount {
		t.Fatalf("results len = %d, want %d", len(resp.Results), simulator.TeamCount)
	}

	// Custom payload with chaos_ms and seed.
	body := `{"simulations": 500, "upset_factor": 0.0, "chaos_ms": 10, "seed": 7}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/simulate", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("custom payload status = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal custom response: %v", err)
	}
	if resp.Simulations != 500 || resp.UpsetFactor != 0.0 {
		t.Fatalf("unexpected custom response: %+v", resp)
	}
}

func TestSimulateValidationErrors(t *testing.T) {
	t.Parallel()

	h, _ := newTestHandler(t, "v1-stable")

	badPayloads := []string{
		`{"simulations": 0}`,
		`{"simulations": 250001}`,
		`{"upset_factor": -0.1}`,
		`{"upset_factor": 1.5}`,
		`{"chaos_ms": -1}`,
		`{"chaos_ms": 5001}`,
		`{"unknown_field": true}`,
		`{not-json}`,
		`{}{}`,
	}

	for _, payload := range badPayloads {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/simulate", bytes.NewBufferString(payload)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("payload %s: status = %d, want 400", payload, rec.Code)
		}
	}
}

func TestSimulateCanceledDuringChaos(t *testing.T) {
	t.Parallel()

	h, _ := newTestHandler(t, "v1-stable")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/simulate", bytes.NewBufferString(`{"simulations": 100, "chaos_ms": 500}`)).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on canceled chaos sleep, got %d", rec.Code)
	}
}

func TestMetricsEndpointExposed(t *testing.T) {
	t.Parallel()

	h, _ := newTestHandler(t, "v1-stable")

	// Trigger one simulation to populate counters/histograms.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/simulate", bytes.NewBufferString(`{"simulations": 100}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("simulate status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "blitz_simulations_total") {
		t.Fatal("expected blitz_simulations_total in /metrics output")
	}
}
