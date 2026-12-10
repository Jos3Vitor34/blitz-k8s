package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Jos3Vitor34/blitz-k8s/internal/simulator"
	"github.com/Jos3Vitor34/blitz-k8s/internal/telemetry"
)

const (
	maxBodyBytes = 1 << 20 // 1 MiB
	maxChaosMS   = 5000
)

// Config holds dependencies for the HTTP API handler.
type Config struct {
	AppVersion     string
	DefaultWorkers int
	Logger         *slog.Logger
	Engine         *simulator.Engine
	Metrics        *telemetry.Metrics
	Ready          *atomic.Bool
}

type simulateRequest struct {
	Simulations *int     `json:"simulations"`
	UpsetFactor *float64 `json:"upset_factor"`
	ChaosMS     *int     `json:"chaos_ms"`
	Seed        *uint64  `json:"seed"`
}

type simulateResponse struct {
	AppVersion  string                 `json:"app_version"`
	Simulations int                    `json:"simulations"`
	UpsetFactor float64                `json:"upset_factor"`
	DurationMS  float64                `json:"duration_ms"`
	Workers     int                    `json:"workers"`
	Results     []simulator.TeamResult `json:"results"`
}

type statusResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// Unwrap exposes the underlying ResponseWriter to http.ResponseController
// so optional interfaces (Flusher, deadlines) keep working through the wrapper.
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// NewHandler constructs the root HTTP handler with routing, headers, and Prometheus metrics.
func NewHandler(cfg Config) http.Handler {
	if cfg.AppVersion == "" {
		cfg.AppVersion = "v1-stable"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	if cfg.Ready == nil {
		cfg.Ready = &atomic.Bool{}
		cfg.Ready.Store(true)
	}

	h := &handler{
		appVersion:     cfg.AppVersion,
		defaultWorkers: cfg.DefaultWorkers,
		logger:         cfg.Logger,
		engine:         cfg.Engine,
		metrics:        cfg.Metrics,
		ready:          cfg.Ready,
	}

	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/simulate", h.instrument("/api/v1/simulate", http.HandlerFunc(h.handleSimulate)))
	mux.Handle("GET /healthz", h.instrument("/healthz", http.HandlerFunc(h.handleHealthz)))
	mux.Handle("GET /readyz", h.instrument("/readyz", http.HandlerFunc(h.handleReadyz)))
	mux.Handle("GET /metrics", h.instrument("/metrics", h.metrics.Handler()))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-App-Version", h.appVersion)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

type handler struct {
	appVersion     string
	defaultWorkers int
	logger         *slog.Logger
	engine         *simulator.Engine
	metrics        *telemetry.Metrics
	ready          *atomic.Bool
}

func (h *handler) instrument(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(rec, r)

		duration := time.Since(start).Seconds()
		statusStr := strconv.Itoa(rec.status)
		h.metrics.HTTPRequestsTotal.WithLabelValues(r.Method, route, statusStr, h.appVersion).Inc()
		h.metrics.HTTPRequestDuration.WithLabelValues(r.Method, route, h.appVersion).Observe(duration)
	})
}

func (h *handler) handleSimulate(w http.ResponseWriter, r *http.Request) {
	// The server closes the request body after the handler returns.
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

	var payload simulateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&payload); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", fmt.Sprintf("invalid request body: %v", err))
		return
	} else if err == nil {
		// Ensure there is no trailing non-whitespace data after the JSON object.
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must contain a single JSON object")
			return
		}
	}

	sims := simulator.DefaultSimulations
	if payload.Simulations != nil {
		sims = *payload.Simulations
	}
	upset := simulator.DefaultUpsetFactor
	if payload.UpsetFactor != nil {
		upset = *payload.UpsetFactor
	}
	chaosMS := 0
	if payload.ChaosMS != nil {
		chaosMS = *payload.ChaosMS
	}
	var seed uint64
	if payload.Seed != nil {
		seed = *payload.Seed
	}

	if sims < simulator.MinSimulations || sims > simulator.MaxSimulations {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", fmt.Sprintf("simulations must be between %d and %d", simulator.MinSimulations, simulator.MaxSimulations))
		return
	}
	if math.IsNaN(upset) || math.IsInf(upset, 0) || upset < simulator.MinUpsetFactor || upset > simulator.MaxUpsetFactor {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", fmt.Sprintf("upset_factor must be between %.1f and %.1f", simulator.MinUpsetFactor, simulator.MaxUpsetFactor))
		return
	}
	if chaosMS < 0 || chaosMS > maxChaosMS {
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", fmt.Sprintf("chaos_ms must be between 0 and %d", maxChaosMS))
		return
	}

	h.metrics.SimulationsInflight.Inc()
	defer h.metrics.SimulationsInflight.Dec()

	if chaosMS > 0 {
		if err := sleepWithContext(r.Context(), time.Duration(chaosMS)*time.Millisecond); err != nil {
			writeError(w, http.StatusServiceUnavailable, "REQUEST_CANCELED", "request canceled during chaos latency injection")
			return
		}
	}

	report, err := h.engine.Run(r.Context(), simulator.Request{
		Simulations: sims,
		UpsetFactor: upset,
		Seed:        seed,
		Workers:     h.defaultWorkers,
	})
	if err != nil {
		if errors.Is(err, simulator.ErrInvalidRequest) {
			writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusServiceUnavailable, "REQUEST_CANCELED", "simulation canceled before completion")
			return
		}
		h.logger.Error("simulation failed", "error", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "simulation failed")
		return
	}

	h.metrics.SimulationsTotal.WithLabelValues(h.appVersion).Add(float64(report.Simulations))

	resp := simulateResponse{
		AppVersion:  h.appVersion,
		Simulations: report.Simulations,
		UpsetFactor: report.UpsetFactor,
		DurationMS:  math.Round(float64(report.Duration.Microseconds())/10.0) / 100.0,
		Workers:     report.Workers,
		Results:     report.Results,
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, statusResponse{
		Status:  "ok",
		Version: h.appVersion,
	})
}

func (h *handler) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if !h.ready.Load() {
		writeJSON(w, http.StatusServiceUnavailable, statusResponse{
			Status:  "draining",
			Version: h.appVersion,
		})
		return
	}
	writeJSON(w, http.StatusOK, statusResponse{
		Status:  "ready",
		Version: h.appVersion,
	})
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{
		Error: errorBody{
			Code:    code,
			Message: message,
		},
	})
}
