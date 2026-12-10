package telemetry

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds the isolated Prometheus registry and all application collectors.
type Metrics struct {
	Registry            *prometheus.Registry
	HTTPRequestsTotal   *prometheus.CounterVec
	HTTPRequestDuration *prometheus.HistogramVec
	SimulationsTotal    *prometheus.CounterVec
	SimulationsInflight prometheus.Gauge
}

// NewMetrics initializes an isolated Prometheus registry with Go runtime,
// process, and blitz-engine application metrics.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()

	httpRequestsTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "blitz_http_requests_total",
			Help: "Total number of HTTP requests processed by blitz-engine.",
		},
		[]string{"method", "route", "status", "app_version"},
	)

	httpRequestDuration := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "blitz_http_request_duration_seconds",
			Help:    "HTTP request latency distribution in seconds.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		},
		[]string{"method", "route", "app_version"},
	)

	simulationsTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "blitz_simulations_total",
			Help: "Total number of NFL Monte Carlo season iterations completed.",
		},
		[]string{"app_version"},
	)

	simulationsInflight := prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "blitz_simulations_inflight",
			Help: "Current number of active /api/v1/simulate requests in flight.",
		},
	)

	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		httpRequestsTotal,
		httpRequestDuration,
		simulationsTotal,
		simulationsInflight,
	)

	return &Metrics{
		Registry:            reg,
		HTTPRequestsTotal:   httpRequestsTotal,
		HTTPRequestDuration: httpRequestDuration,
		SimulationsTotal:    simulationsTotal,
		SimulationsInflight: simulationsInflight,
	}
}

// Handler returns the HTTP handler serving Prometheus exposition metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{
		Registry: m.Registry,
	})
}
