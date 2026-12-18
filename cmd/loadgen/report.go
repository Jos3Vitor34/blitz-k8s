package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const barWidth = 40

// LatencySummary holds latency statistics over every completed HTTP response.
type LatencySummary struct {
	Min  time.Duration
	Mean time.Duration
	P50  time.Duration
	P95  time.Duration
	P99  time.Duration
	Max  time.Duration
}

// VersionShare is the share of responses served by one X-App-Version.
type VersionShare struct {
	Version string
	Count   int
	Percent float64
}

// StatusCount is the number of responses observed for one HTTP status code.
type StatusCount struct {
	Status int
	Count  int
}

// Report is the consolidated outcome of a load test run.
type Report struct {
	Config  Config
	Elapsed time.Duration

	// Total counts every finished request: HTTP responses plus transport errors.
	Total           int
	Success         int // 2xx
	ClientErrors    int // 4xx
	ServerErrors    int // 5xx
	OtherStatus     int // 1xx/3xx
	TransportErrors int
	FirstError      string

	Statuses []StatusCount
	Latency  LatencySummary
	Versions []VersionShare
}

// Errors counts every request that did not end in a 2xx response.
func (r Report) Errors() int { return r.Total - r.Success }

// AchievedRPS is the effective request throughput over the whole run.
func (r Report) AchievedRPS() float64 {
	if r.Elapsed <= 0 {
		return 0
	}
	return float64(r.Total) / r.Elapsed.Seconds()
}

// SuccessRate returns the 2xx share of all requests as a percentage.
func (r Report) SuccessRate() float64 { return pct(r.Success, r.Total) }

// ErrorRate returns the non-2xx share of all requests as a percentage.
func (r Report) ErrorRate() float64 { return pct(r.Errors(), r.Total) }

func buildReport(cfg Config, elapsed time.Duration, c *collector) Report {
	r := Report{
		Config:          cfg,
		Elapsed:         elapsed,
		TransportErrors: c.transportErrors,
		Latency:         summarizeLatencies(c.latencies),
		Versions:        versionBreakdown(c.versionCounts),
	}
	if c.firstError != nil {
		r.FirstError = c.firstError.Error()
	}

	for status, n := range c.statusCounts {
		r.Statuses = append(r.Statuses, StatusCount{Status: status, Count: n})
		switch {
		case status >= 200 && status < 300:
			r.Success += n
		case status >= 400 && status < 500:
			r.ClientErrors += n
		case status >= 500 && status < 600:
			r.ServerErrors += n
		default:
			r.OtherStatus += n
		}
	}
	slices.SortFunc(r.Statuses, func(a, b StatusCount) int { return cmp.Compare(a.Status, b.Status) })

	r.Total = r.Success + r.ClientErrors + r.ServerErrors + r.OtherStatus + r.TransportErrors
	return r
}

// summarizeLatencies sorts samples in place and computes summary statistics.
func summarizeLatencies(samples []time.Duration) LatencySummary {
	if len(samples) == 0 {
		return LatencySummary{}
	}
	slices.Sort(samples)

	var sum time.Duration
	for _, s := range samples {
		sum += s
	}
	return LatencySummary{
		Min:  samples[0],
		Mean: sum / time.Duration(len(samples)),
		P50:  percentile(samples, 50),
		P95:  percentile(samples, 95),
		P99:  percentile(samples, 99),
		Max:  samples[len(samples)-1],
	}
}

// percentile returns the p-th percentile (0..100) of an ascending-sorted slice
// using the nearest-rank method: the smallest sample such that at least p% of
// all samples are less than or equal to it. It returns 0 for an empty slice.
func percentile(sorted []time.Duration, p float64) time.Duration {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	// p*n/100 (rather than p/100*n) keeps integer inputs exact in float64.
	rank := int(math.Ceil(p * float64(n) / 100))
	return sorted[max(rank, 1)-1]
}

// versionBreakdown converts per-version counts into shares sorted by count
// (descending), then version name, so the output is deterministic.
func versionBreakdown(counts map[string]int) []VersionShare {
	total := 0
	for _, n := range counts {
		total += n
	}
	if total == 0 {
		return nil
	}

	shares := make([]VersionShare, 0, len(counts))
	for version, n := range counts {
		shares = append(shares, VersionShare{Version: version, Count: n, Percent: pct(n, total)})
	}
	slices.SortFunc(shares, func(a, b VersionShare) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Version, b.Version)
	})
	return shares
}

func pct(part, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(part) * 100 / float64(total)
}

// Print writes the human-readable terminal report to w.
func (r Report) Print(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	cfg := r.Config

	lines := []string{
		"",
		"blitz-loadgen report",
		"====================",
		fmt.Sprintf("Target\tPOST %s", cfg.URL),
		fmt.Sprintf("Payload\tsimulations=%d upset_factor=%g chaos_ms=%d", cfg.Simulations, cfg.UpsetFactor, cfg.ChaosMS),
		fmt.Sprintf("Concurrency\t%d workers", cfg.Concurrency),
		fmt.Sprintf("Keep-alive\t%s", onOff(cfg.KeepAlive)),
		fmt.Sprintf("Duration\t%s (planned %s)", r.Elapsed.Round(10*time.Millisecond), cfg.Duration),
		fmt.Sprintf("Requests\t%d", r.Total),
		fmt.Sprintf("Achieved RPS\t%.2f (target %.2f)", r.AchievedRPS(), cfg.RPS),
		fmt.Sprintf("Success (2xx)\t%d (%.2f%%)", r.Success, r.SuccessRate()),
		fmt.Sprintf("Errors\t%d (%.2f%%)  [4xx=%d 5xx=%d transport=%d other=%d]",
			r.Errors(), r.ErrorRate(), r.ClientErrors, r.ServerErrors, r.TransportErrors, r.OtherStatus),
	}
	if r.FirstError != "" {
		lines = append(lines, fmt.Sprintf("First error\t%s", r.FirstError))
	}

	lines = append(lines, "", "Latency (ms)", "  min\tp50\tp95\tp99\tmax\tmean")
	l := r.Latency
	lines = append(lines, fmt.Sprintf("  %s\t%s\t%s\t%s\t%s\t%s",
		ms(l.Min), ms(l.P50), ms(l.P95), ms(l.P99), ms(l.Max), ms(l.Mean)))

	lines = append(lines, "", "Status codes")
	if len(r.Statuses) == 0 {
		lines = append(lines, "  (no HTTP responses)")
	}
	for _, s := range r.Statuses {
		lines = append(lines, fmt.Sprintf("  %d\t%d", s.Status, s.Count))
	}

	lines = append(lines, "", "Traffic split by X-App-Version")
	if len(r.Versions) == 0 {
		lines = append(lines, "  (no HTTP responses)")
	}
	for _, v := range r.Versions {
		bar := strings.Repeat("#", int(math.Round(v.Percent*barWidth/100)))
		lines = append(lines, fmt.Sprintf("  %s\t%d\t%6.2f%%\t%s", v.Version, v.Count, v.Percent, bar))
	}

	for _, line := range lines {
		if _, err := fmt.Fprintln(tw, line); err != nil {
			return fmt.Errorf("write report: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush report: %w", err)
	}
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.2f", float64(d)/float64(time.Millisecond))
}
