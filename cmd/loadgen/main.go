// Command blitz-loadgen drives constant-rate concurrent HTTP load against the
// blitz-engine simulate endpoint and prints a latency, error, and
// X-App-Version traffic split report.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		logger.Error("invalid configuration", "error", err)
		os.Exit(2)
	}

	os.Exit(run(cfg, logger, os.Stdout))
}

// run executes the load test and returns the process exit code: 0 when at
// least one request succeeded, 1 otherwise.
func run(cfg Config, logger *slog.Logger, out io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting load test",
		"url", cfg.URL,
		"rps", cfg.RPS,
		"duration", cfg.Duration.String(),
		"concurrency", cfg.Concurrency,
		"simulations", cfg.Simulations,
		"upset_factor", cfg.UpsetFactor,
		"chaos_ms", cfg.ChaosMS,
		"timeout", cfg.Timeout.String(),
	)

	report, err := Run(ctx, cfg)
	if err != nil {
		logger.Error("load test failed", "error", err)
		return 1
	}
	if ctx.Err() != nil {
		logger.Warn("load test interrupted; reporting partial results")
	}

	if err := report.Print(out); err != nil {
		logger.Error("failed to print report", "error", err)
		return 1
	}
	if report.Success == 0 {
		logger.Error("no successful requests", "total", report.Total, "first_error", report.FirstError)
		return 1
	}
	return 0
}
