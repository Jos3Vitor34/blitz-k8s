package telemetry

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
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

// The Grafana dashboard queries metrics by name, so a rename here would leave
// its panels empty without failing anything else.
func TestDashboardQueriesExistingMetrics(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../../deploy/helm/blitz-engine/dashboards/blitz-engine.json")
	if err != nil {
		t.Fatalf("read dashboard: %v", err)
	}

	m := NewMetrics()
	m.HTTPRequestsTotal.WithLabelValues("POST", "/api/v1/simulate", "200", "v1-stable").Inc()
	m.HTTPRequestDuration.WithLabelValues("POST", "/api/v1/simulate", "v1-stable").Observe(0.02)
	m.SimulationsTotal.WithLabelValues("v1-stable").Inc()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	exposed := rec.Body.String()

	queried := regexp.MustCompile(`blitz_[a-z0-9_]+`).FindAllString(string(raw), -1)
	if len(queried) == 0 {
		t.Fatal("the dashboard queries no blitz_* metric")
	}
	for _, name := range queried {
		if !strings.Contains(exposed, "\n"+name+"{") && !strings.Contains(exposed, "\n"+name+" ") {
			t.Errorf("the dashboard queries %q, which /metrics does not expose", name)
		}
	}
}

// Two releases can share a namespace, so a selector without $service would mix
// the pods, CPU requests or HPA of one release into the panels of the other.
func TestDashboardQueriesAreScopedToTheService(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../../deploy/helm/blitz-engine/dashboards/blitz-engine.json")
	if err != nil {
		t.Fatalf("read dashboard: %v", err)
	}
	var dashboard struct {
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &dashboard); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}

	selector := regexp.MustCompile(`[a-z_:][a-z0-9_:]*\{[^}]*\}`)
	checked := 0
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			for _, sel := range selector.FindAllString(target.Expr, -1) {
				checked++
				if !strings.Contains(sel, "$service") || !strings.Contains(sel, `namespace="$namespace"`) {
					t.Errorf("panel %q: %s is not scoped to the selected release", panel.Title, sel)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no metric selector in the dashboard")
	}
}
