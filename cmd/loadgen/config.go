package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"time"
)

// Payload bounds mirror the POST /api/v1/simulate contract (SPEC.md §4.3) so
// misconfigured runs fail fast instead of producing a report full of 400s.
const (
	minSimulations = 1
	maxSimulations = 250000
	maxChaosMS     = 5000
	maxConcurrency = 10000
)

// Config holds the load test parameters supplied via command-line flags.
type Config struct {
	URL         string
	RPS         float64
	Duration    time.Duration
	Concurrency int
	Simulations int
	UpsetFactor float64
	ChaosMS     int
	Timeout     time.Duration
	// KeepAlive reuses TCP connections across requests. Disabling it makes
	// kube-proxy pick an endpoint per request, which a canary split needs.
	KeepAlive bool
}

func defaultConfig() Config {
	return Config{
		URL:         "http://localhost:8080/api/v1/simulate",
		RPS:         50,
		Duration:    30 * time.Second,
		Concurrency: 16,
		Simulations: 10000,
		UpsetFactor: 0.15,
		ChaosMS:     0,
		Timeout:     10 * time.Second,
		KeepAlive:   true,
	}
}

// parseFlags parses args into a validated Config. It returns flag.ErrHelp when
// -h/--help is requested.
func parseFlags(args []string, output io.Writer) (Config, error) {
	cfg := defaultConfig()

	fs := flag.NewFlagSet("blitz-loadgen", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&cfg.URL, "url", cfg.URL, "target simulation endpoint")
	fs.Float64Var(&cfg.RPS, "rps", cfg.RPS, "target requests per second (constant rate)")
	fs.DurationVar(&cfg.Duration, "duration", cfg.Duration, "total test duration")
	fs.IntVar(&cfg.Concurrency, "concurrency", cfg.Concurrency, "number of concurrent worker goroutines")
	fs.IntVar(&cfg.Simulations, "simulations", cfg.Simulations, "simulations value sent in each request payload")
	fs.Float64Var(&cfg.UpsetFactor, "upset-factor", cfg.UpsetFactor, "upset_factor value sent in each request payload")
	fs.IntVar(&cfg.ChaosMS, "chaos-ms", cfg.ChaosMS, "chaos_ms value sent in each request payload")
	fs.DurationVar(&cfg.Timeout, "timeout", cfg.Timeout, "per-request HTTP timeout")
	fs.BoolVar(&cfg.KeepAlive, "keepalive", cfg.KeepAlive,
		"reuse TCP connections across requests (disable to spread load per request across Service endpoints)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate reports every invalid field at once.
func (c Config) Validate() error {
	var errs []error

	u, err := url.Parse(c.URL)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("--url: %w", err))
	case u.Scheme != "http" && u.Scheme != "https":
		errs = append(errs, fmt.Errorf("--url: scheme must be http or https, got %q", u.Scheme))
	case u.Host == "":
		errs = append(errs, errors.New("--url: host must not be empty"))
	}

	if math.IsNaN(c.RPS) || math.IsInf(c.RPS, 0) || c.RPS <= 0 {
		errs = append(errs, fmt.Errorf("--rps must be a positive number, got %v", c.RPS))
	}
	if c.Duration <= 0 {
		errs = append(errs, fmt.Errorf("--duration must be positive, got %s", c.Duration))
	}
	if c.Concurrency < 1 || c.Concurrency > maxConcurrency {
		errs = append(errs, fmt.Errorf("--concurrency must be between 1 and %d, got %d", maxConcurrency, c.Concurrency))
	}
	if c.Simulations < minSimulations || c.Simulations > maxSimulations {
		errs = append(errs, fmt.Errorf("--simulations must be between %d and %d, got %d", minSimulations, maxSimulations, c.Simulations))
	}
	if math.IsNaN(c.UpsetFactor) || c.UpsetFactor < 0 || c.UpsetFactor > 1 {
		errs = append(errs, fmt.Errorf("--upset-factor must be between 0.0 and 1.0, got %v", c.UpsetFactor))
	}
	if c.ChaosMS < 0 || c.ChaosMS > maxChaosMS {
		errs = append(errs, fmt.Errorf("--chaos-ms must be between 0 and %d, got %d", maxChaosMS, c.ChaosMS))
	}
	if c.Timeout <= 0 {
		errs = append(errs, fmt.Errorf("--timeout must be positive, got %s", c.Timeout))
	}

	return errors.Join(errs...)
}
