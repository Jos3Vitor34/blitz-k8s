package main

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func msSeq(from, to int) []time.Duration {
	out := make([]time.Duration, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, time.Duration(i)*time.Millisecond)
	}
	return out
}

func TestPercentile(t *testing.T) {
	t.Parallel()

	oneToHundred := msSeq(1, 100)
	oneToTen := msSeq(1, 10)
	oneToThousand := msSeq(1, 1000)

	tests := []struct {
		name   string
		sorted []time.Duration
		p      float64
		want   time.Duration
	}{
		{"empty", nil, 50, 0},
		{"single p50", []time.Duration{7 * time.Millisecond}, 50, 7 * time.Millisecond},
		{"single p99", []time.Duration{7 * time.Millisecond}, 99, 7 * time.Millisecond},
		{"1..100 p0 is min", oneToHundred, 0, 1 * time.Millisecond},
		{"1..100 p50", oneToHundred, 50, 50 * time.Millisecond},
		{"1..100 p95", oneToHundred, 95, 95 * time.Millisecond},
		{"1..100 p99", oneToHundred, 99, 99 * time.Millisecond},
		{"1..100 p100 is max", oneToHundred, 100, 100 * time.Millisecond},
		{"1..10 p50", oneToTen, 50, 5 * time.Millisecond},
		{"1..10 p95 rounds rank up", oneToTen, 95, 10 * time.Millisecond},
		{"1..10 p99 rounds rank up", oneToTen, 99, 10 * time.Millisecond},
		{"1..1000 p95 exact rank", oneToThousand, 95, 950 * time.Millisecond},
		{"1..1000 p99 exact rank", oneToThousand, 99, 990 * time.Millisecond},
		{"1..1000 p99.9", oneToThousand, 99.9, 999 * time.Millisecond},
		{"negative p clamps to min", oneToTen, -5, 1 * time.Millisecond},
		{"p above 100 clamps to max", oneToTen, 150, 10 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := percentile(tt.sorted, tt.p); got != tt.want {
				t.Fatalf("percentile(p=%v) = %s, want %s", tt.p, got, tt.want)
			}
		})
	}
}

func TestSummarizeLatenciesSortsUnorderedSamples(t *testing.T) {
	t.Parallel()

	samples := msSeq(1, 100)
	rng := rand.New(rand.NewPCG(1, 2))
	rng.Shuffle(len(samples), func(i, j int) { samples[i], samples[j] = samples[j], samples[i] })

	got := summarizeLatencies(samples)
	want := LatencySummary{
		Min:  1 * time.Millisecond,
		Mean: 50500 * time.Microsecond,
		P50:  50 * time.Millisecond,
		P95:  95 * time.Millisecond,
		P99:  99 * time.Millisecond,
		Max:  100 * time.Millisecond,
	}
	if got != want {
		t.Fatalf("summarizeLatencies() = %+v, want %+v", got, want)
	}

	if empty := summarizeLatencies(nil); empty != (LatencySummary{}) {
		t.Fatalf("summarizeLatencies(nil) = %+v, want zero value", empty)
	}
}

func TestVersionBreakdown(t *testing.T) {
	t.Parallel()

	t.Run("canary 90/10 split", func(t *testing.T) {
		t.Parallel()
		got := versionBreakdown(map[string]int{"v2-canary": 100, "v1-stable": 900})
		want := []VersionShare{
			{Version: "v1-stable", Count: 900, Percent: 90},
			{Version: "v2-canary", Count: 100, Percent: 10},
		}
		assertShares(t, got, want)
	})

	t.Run("ties are ordered by version name", func(t *testing.T) {
		t.Parallel()
		got := versionBreakdown(map[string]int{"v2-canary": 5, "v1-stable": 5, missingVersion: 10})
		want := []VersionShare{
			{Version: missingVersion, Count: 10, Percent: 50},
			{Version: "v1-stable", Count: 5, Percent: 25},
			{Version: "v2-canary", Count: 5, Percent: 25},
		}
		assertShares(t, got, want)
	})

	t.Run("single version is 100 percent", func(t *testing.T) {
		t.Parallel()
		assertShares(t, versionBreakdown(map[string]int{"v1-stable": 3}),
			[]VersionShare{{Version: "v1-stable", Count: 3, Percent: 100}})
	})

	t.Run("no responses", func(t *testing.T) {
		t.Parallel()
		if got := versionBreakdown(map[string]int{}); got != nil {
			t.Fatalf("versionBreakdown(empty) = %+v, want nil", got)
		}
	})
}

func assertShares(t *testing.T, got, want []VersionShare) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d shares %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("share[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCollectorRecordsAndMerges(t *testing.T) {
	t.Parallel()

	a := newCollector(4)
	a.recordResponse(200, "v1-stable", 10*time.Millisecond)
	a.recordResponse(200, "v1-stable", 20*time.Millisecond)
	a.recordResponse(503, "v2-canary", 5*time.Millisecond)

	b := newCollector(4)
	b.recordResponse(200, "", 30*time.Millisecond)
	b.recordResponse(400, "v1-stable", 1*time.Millisecond)
	firstErr := errors.New("dial tcp: connection refused")
	b.recordTransportError(firstErr)
	b.recordTransportError(errors.New("second error"))

	a.merge(b)

	if got := len(a.latencies); got != 5 {
		t.Fatalf("latency samples = %d, want 5 (transport errors carry no latency)", got)
	}
	if a.versionCounts["v1-stable"] != 3 || a.versionCounts["v2-canary"] != 1 || a.versionCounts[missingVersion] != 1 {
		t.Fatalf("versionCounts = %v", a.versionCounts)
	}
	if a.statusCounts[200] != 3 || a.statusCounts[400] != 1 || a.statusCounts[503] != 1 {
		t.Fatalf("statusCounts = %v", a.statusCounts)
	}
	if a.transportErrors != 2 || !errors.Is(a.firstError, firstErr) {
		t.Fatalf("transportErrors = %d firstError = %v", a.transportErrors, a.firstError)
	}
}

func TestBuildReportClassifiesOutcomes(t *testing.T) {
	t.Parallel()

	c := newCollector(0)
	for range 6 {
		c.recordResponse(200, "v1-stable", 10*time.Millisecond)
	}
	c.recordResponse(201, "v1-stable", 10*time.Millisecond)
	c.recordResponse(400, "v1-stable", time.Millisecond)
	c.recordResponse(503, "v2-canary", time.Millisecond)
	c.recordResponse(302, "v1-stable", time.Millisecond)
	c.recordTransportError(errors.New("timeout"))

	cfg := defaultConfig()
	r := buildReport(cfg, 2*time.Second, c)

	if r.Total != 11 || r.Success != 7 || r.ClientErrors != 1 || r.ServerErrors != 1 || r.OtherStatus != 1 || r.TransportErrors != 1 {
		t.Fatalf("unexpected classification: %+v", r)
	}
	if r.Errors() != 4 {
		t.Fatalf("Errors() = %d, want 4", r.Errors())
	}
	if got := r.AchievedRPS(); got != 5.5 {
		t.Fatalf("AchievedRPS() = %v, want 5.5", got)
	}
	if got, want := r.SuccessRate()+r.ErrorRate(), 100.0; got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("success + error rate = %v, want 100", got)
	}
	if r.FirstError != "timeout" {
		t.Fatalf("FirstError = %q", r.FirstError)
	}
	wantStatuses := []int{200, 201, 302, 400, 503}
	for i, s := range r.Statuses {
		if s.Status != wantStatuses[i] {
			t.Fatalf("Statuses not sorted: %+v", r.Statuses)
		}
	}
}

func TestEmptyReportIsSafe(t *testing.T) {
	t.Parallel()

	r := buildReport(defaultConfig(), 0, newCollector(0))
	if r.AchievedRPS() != 0 || r.SuccessRate() != 0 || r.ErrorRate() != 0 {
		t.Fatalf("empty report rates must be zero: %+v", r)
	}

	var buf bytes.Buffer
	if err := r.Print(&buf); err != nil {
		t.Fatalf("Print(): %v", err)
	}
	if !strings.Contains(buf.String(), "(no HTTP responses)") {
		t.Fatalf("expected empty-state marker, got:\n%s", buf.String())
	}
}

func TestReportPrint(t *testing.T) {
	t.Parallel()

	c := newCollector(0)
	for i := range 100 {
		version := "v1-stable"
		if i%10 == 0 {
			version = "v2-canary"
		}
		c.recordResponse(200, version, time.Duration(i+1)*time.Millisecond)
	}

	var buf bytes.Buffer
	if err := buildReport(defaultConfig(), 2*time.Second, c).Print(&buf); err != nil {
		t.Fatalf("Print(): %v", err)
	}
	out := buf.String()

	for _, want := range []string{
		"Requests      100",
		"Achieved RPS  50.00 (target 50.00)",
		"Success (2xx)  100 (100.00%)",
		"50.00  95.00  99.00",
		"v1-stable  90",
		"90.00%",
		"v2-canary  10",
		"10.00%",
	} {
		if !strings.Contains(strings.Join(strings.Fields(out), "  "), strings.Join(strings.Fields(want), "  ")) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

func TestReportShowsKeepAlive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		keepAlive bool
		want      string
	}{{true, "Keep-alive  on"}, {false, "Keep-alive  off"}} {
		cfg := defaultConfig()
		cfg.KeepAlive = tc.keepAlive
		var buf bytes.Buffer
		if err := buildReport(cfg, time.Second, newCollector(0)).Print(&buf); err != nil {
			t.Fatalf("Print(): %v", err)
		}
		if got := strings.Join(strings.Fields(buf.String()), "  "); !strings.Contains(got, tc.want) {
			t.Errorf("report missing %q:\n%s", tc.want, buf.String())
		}
	}
}
