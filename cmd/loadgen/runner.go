package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	versionHeader  = "X-App-Version"
	missingVersion = "(missing)"
	userAgent      = "blitz-loadgen/1.0"

	// maxDrainBytes bounds how much of each response body is read. Bodies must be
	// fully drained for keep-alive reuse; a simulate response is ~5 KiB.
	maxDrainBytes = 4 << 20

	// maxSamplesHint caps per-worker latency slice preallocation for very long runs.
	maxSamplesHint = 1 << 16
)

type simulatePayload struct {
	Simulations int     `json:"simulations"`
	UpsetFactor float64 `json:"upset_factor"`
	ChaosMS     int     `json:"chaos_ms"`
}

// collector accumulates the results observed by a single worker. Each worker
// owns its collector exclusively, so recording needs no synchronization;
// collectors are merged once after all workers have exited.
type collector struct {
	latencies       []time.Duration
	statusCounts    map[int]int
	versionCounts   map[string]int
	transportErrors int
	firstError      error
}

func newCollector(capHint int) *collector {
	return &collector{
		latencies:     make([]time.Duration, 0, min(max(capHint, 0), maxSamplesHint)),
		statusCounts:  make(map[int]int),
		versionCounts: make(map[string]int),
	}
}

func (c *collector) recordResponse(status int, version string, latency time.Duration) {
	if version == "" {
		version = missingVersion
	}
	c.latencies = append(c.latencies, latency)
	c.statusCounts[status]++
	c.versionCounts[version]++
}

func (c *collector) recordTransportError(err error) {
	c.transportErrors++
	if c.firstError == nil {
		c.firstError = err
	}
}

func (c *collector) merge(other *collector) {
	c.latencies = append(c.latencies, other.latencies...)
	for status, n := range other.statusCounts {
		c.statusCounts[status] += n
	}
	for version, n := range other.versionCounts {
		c.versionCounts[version] += n
	}
	c.transportErrors += other.transportErrors
	if c.firstError == nil {
		c.firstError = other.firstError
	}
}

// target bundles the immutable state shared by all workers.
type target struct {
	url     string
	body    []byte
	client  *http.Client
	limiter *rate.Limiter
}

// newHTTPClient builds a client whose transport keeps one idle connection per
// worker alive, so steady-state load reuses connections instead of paying a
// TCP handshake per request (the default MaxIdleConnsPerHost is only 2).
// With cfg.KeepAlive off every request dials a new connection instead.
func newHTTPClient(cfg Config) *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          cfg.Concurrency * 2,
		MaxIdleConnsPerHost:   cfg.Concurrency,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableKeepAlives:     !cfg.KeepAlive,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   cfg.Timeout,
		// Report redirects as-is instead of silently following them (a 301/302
		// would turn the POST into a GET).
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Run executes the load test described by cfg and returns the aggregated report.
//
// Request pacing stops when cfg.Duration elapses or ctx is canceled. Requests
// already in flight when the pacing window closes are allowed to complete
// (bounded by cfg.Timeout); canceling ctx aborts them and they are excluded
// from the report.
func Run(ctx context.Context, cfg Config) (Report, error) {
	if err := cfg.Validate(); err != nil {
		return Report{}, fmt.Errorf("invalid config: %w", err)
	}

	body, err := json.Marshal(simulatePayload{
		Simulations: cfg.Simulations,
		UpsetFactor: cfg.UpsetFactor,
		ChaosMS:     cfg.ChaosMS,
	})
	if err != nil {
		return Report{}, fmt.Errorf("encode request payload: %w", err)
	}

	client := newHTTPClient(cfg)
	defer client.CloseIdleConnections()

	t := &target{
		url:     cfg.URL,
		body:    body,
		client:  client,
		limiter: rate.NewLimiter(rate.Limit(cfg.RPS), max(1, cfg.Concurrency)),
	}

	paceCtx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()

	expected := int(cfg.RPS*cfg.Duration.Seconds()) + 1
	collectors := make([]*collector, cfg.Concurrency)

	start := time.Now()
	var wg sync.WaitGroup
	for i := range collectors {
		c := newCollector(expected/cfg.Concurrency + 1)
		collectors[i] = c
		wg.Go(func() {
			t.work(ctx, paceCtx, c)
		})
	}
	wg.Wait()
	elapsed := time.Since(start)

	merged := newCollector(expected)
	for _, c := range collectors {
		merged.merge(c)
	}
	return buildReport(cfg, elapsed, merged), nil
}

// work issues paced requests until paceCtx is done.
func (t *target) work(ctx, paceCtx context.Context, c *collector) {
	for {
		// Wait fails fast once paceCtx is done or when the next token would only
		// become available after its deadline, which ends the run cleanly.
		if err := t.limiter.Wait(paceCtx); err != nil {
			return
		}
		t.fire(ctx, c)
	}
}

func (t *target) fire(ctx context.Context, c *collector) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(t.body))
	if err != nil {
		c.recordTransportError(fmt.Errorf("build request: %w", err))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	start := time.Now()
	resp, err := t.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return // aborted by the operator, not a failure of the target
		}
		c.recordTransportError(err)
		return
	}

	// Drain the body so the connection returns to the idle pool for reuse.
	_, copyErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	closeErr := resp.Body.Close()
	latency := time.Since(start)

	if err := errors.Join(copyErr, closeErr); err != nil {
		if ctx.Err() != nil {
			return
		}
		c.recordTransportError(fmt.Errorf("read response body: %w", err))
		return
	}
	c.recordResponse(resp.StatusCode, resp.Header.Get(versionHeader), latency)
}
