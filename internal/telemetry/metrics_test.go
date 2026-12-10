package telemetry

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewMetricsIsolatedRegistry(t *testing.T) {
	t.Parallel()

	// Creating multiple Metrics instances must not panic on global registration.
	m1 := NewMetrics()
	m2 := NewMetrics()

	m1.HTTPRequestsTotal.WithLabelValues("POST", "/api/v1/simulate", "200", "v1-stable").Inc()
	m1.HTTPRequestDuration.WithLabelValues("POST", "/api/v1/simulate", "v1-stable").Observe(0.02)
	m1.SimulationsTotal.WithLabelValues("v1-stable").Add(10000)
	m1.SimulationsInflight.Set(2)

	m2.SimulationsTotal.WithLabelValues("v2-canary").Add(500)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m1.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /metrics, got %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"blitz_http_requests_total",
		"blitz_http_request_duration_seconds",
		"blitz_simulations_total",
		"blitz_simulations_inflight",
		`app_version="v1-stable"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("expected /metrics output to contain %q", want)
		}
	}
	if strings.Contains(body, `app_version="v2-canary"`) {
		t.Error("registry isolation violated: m1 output contains m2 label")
	}
}
