package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Jos3Vitor34/blitz-k8s/internal/httpapi"
	"github.com/Jos3Vitor34/blitz-k8s/internal/simulator"
	"github.com/Jos3Vitor34/blitz-k8s/internal/telemetry"
)

const (
	drainDelay      = 3 * time.Second
	shutdownTimeout = 15 * time.Second
)

func main() {
	appVersion := envOrDefault("APP_VERSION", "v1-stable")
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(envOrDefault("LOG_LEVEL", "info")),
	})).With("app_version", appVersion)

	if err := run(logger, appVersion); err != nil {
		logger.Error("blitz-engine terminated with error", "error", err)
		os.Exit(1)
	}
}

// run wires dependencies, serves HTTP, and executes the graceful shutdown
// sequence. It returns instead of exiting so that every deferred cleanup runs.
func run(logger *slog.Logger, appVersion string) error {
	port := envOrDefault("PORT", "8080")

	simWorkers, err := parseIntEnv("SIM_WORKERS", 0)
	if err != nil || simWorkers < 0 {
		logger.Warn("invalid SIM_WORKERS value; falling back to GOMAXPROCS", "value", os.Getenv("SIM_WORKERS"), "error", err)
		simWorkers = 0
	}

	engine, err := simulator.NewDefaultEngine()
	if err != nil {
		return fmt.Errorf("initialize simulation engine: %w", err)
	}

	metrics := telemetry.NewMetrics()
	ready := &atomic.Bool{}
	ready.Store(true)

	handler := httpapi.NewHandler(httpapi.Config{
		AppVersion:     appVersion,
		DefaultWorkers: simWorkers,
		Logger:         logger,
		Engine:         engine,
		Metrics:        metrics,
		Ready:          ready,
	})

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Buffered so the serving goroutine never blocks, even if run has already returned.
	errCh := make(chan error, 1)
	go func() {
		logger.Info("blitz-engine listening", "port", port, "sim_workers", simWorkers)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	case <-sigCtx.Done():
	}

	// Step 1: Immediately flip readiness probe to 503 Service Unavailable.
	ready.Store(false)
	logger.Info("shutdown signal received; readiness set to draining", "drain_delay", drainDelay.String())

	// Step 2: Allow Kubernetes EndpointSlices and kube-proxy to remove this pod from routing.
	time.Sleep(drainDelay)

	// Step 3: Gracefully drain in-flight HTTP requests.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	logger.Info("draining in-flight requests", "timeout", shutdownTimeout.String())
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	// ListenAndServe returns http.ErrServerClosed once Shutdown begins; reap the goroutine.
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	logger.Info("blitz-engine stopped cleanly")
	return nil
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func parseIntEnv(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback, fmt.Errorf("parse %s: %w", key, err)
	}
	return v, nil
}
