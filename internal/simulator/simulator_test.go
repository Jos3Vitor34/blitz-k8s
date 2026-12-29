package simulator

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
)

func TestNewDefaultEngine(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine() unexpected error: %v", err)
	}
	// eng.teams is a fixed-size array, so assert it was actually populated.
	for i, team := range eng.teams {
		if team.ID == "" || team.Elo <= 0 {
			t.Fatalf("team at index %d not populated: %+v", i, team)
		}
	}
}

func TestNewEngineValidation(t *testing.T) {
	t.Parallel()

	if _, err := NewEngine([]byte(`not-json`)); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if _, err := NewEngine([]byte(`[]`)); err == nil {
		t.Fatal("expected error for empty team list")
	}
}

func TestRunInvariants(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	report, err := eng.Run(context.Background(), Request{
		Simulations: 10000,
		UpsetFactor: DefaultUpsetFactor,
		Seed:        42,
		Workers:     4,
	})
	if err != nil {
		t.Fatalf("Run(): %v", err)
	}

	if report.Simulations != 10000 {
		t.Fatalf("expected 10000 simulations, got %d", report.Simulations)
	}
	if report.Workers != 4 {
		t.Fatalf("expected 4 workers, got %d", report.Workers)
	}
	if len(report.Results) != TeamCount {
		t.Fatalf("expected %d results, got %d", TeamCount, len(report.Results))
	}

	var sumSB, sumConf, sumDiv, sumPlayoff float64
	for i, r := range report.Results {
		sumSB += r.SuperBowlWinPct
		sumConf += r.ConferenceWinPct
		sumDiv += r.DivisionWinPct
		sumPlayoff += r.PlayoffPct

		if i > 0 && r.SuperBowlWinPct > report.Results[i-1].SuperBowlWinPct {
			t.Fatalf("results not sorted descending by SuperBowlWinPct at index %d", i)
		}
	}

	assertNear(t, "SuperBowl sum", sumSB, 100.0, 0.5)
	assertNear(t, "Conference sum", sumConf, 200.0, 0.5)
	assertNear(t, "Division sum", sumDiv, 800.0, 0.5)
	assertNear(t, "Playoff sum", sumPlayoff, 1400.0, 0.5)
}

func TestRunDeterministicWithSeed(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	req := Request{Simulations: 5000, UpsetFactor: 0.2, Seed: 123456, Workers: 2}
	r1, err := eng.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("first Run(): %v", err)
	}
	r2, err := eng.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("second Run(): %v", err)
	}

	for i := range TeamCount {
		if r1.Results[i] != r2.Results[i] {
			t.Fatalf("mismatch at index %d: %+v vs %+v", i, r1.Results[i], r2.Results[i])
		}
	}
}

// The same seed must give the same odds on a 24-thread laptop and in a pod
// limited to half a CPU, so the worker count must not leak into the results.
func TestRunSeededResultsIgnoreWorkerCount(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	// 10000 is not a multiple of chunkSize, so the last chunk is a partial one.
	req := Request{Simulations: 10000, UpsetFactor: 0.2, Seed: 42, Workers: 1}
	want, err := eng.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run() with 1 worker: %v", err)
	}

	for _, workers := range []int{2, 3, 7, 24} {
		req.Workers = workers
		got, err := eng.Run(context.Background(), req)
		if err != nil {
			t.Fatalf("Run() with %d workers: %v", workers, err)
		}
		if got.Workers != workers {
			t.Errorf("Run() used %d workers, want %d", got.Workers, workers)
		}
		if !slices.Equal(got.Results, want.Results) {
			t.Errorf("%d workers: results differ from the 1-worker run; first team: got %+v, want %+v",
				workers, got.Results[0], want.Results[0])
		}
	}
}

func TestRunReportsOnlyWorkersWithWork(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	cases := []struct{ simulations, workers, want int }{
		{simulations: 1, workers: 8, want: 1},
		{simulations: 256, workers: 8, want: 1},
		{simulations: 257, workers: 8, want: 2},
		{simulations: 10000, workers: 8, want: 8},
	}
	for _, tc := range cases {
		report, err := eng.Run(context.Background(), Request{Simulations: tc.simulations, Workers: tc.workers, Seed: 1})
		if err != nil {
			t.Fatalf("Run(%+v): %v", tc, err)
		}
		if report.Workers != tc.want {
			t.Errorf("simulations=%d workers=%d: report.Workers = %d, want %d", tc.simulations, tc.workers, report.Workers, tc.want)
		}
	}
}

func TestRunValidationErrors(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	cases := []Request{
		{Simulations: 0, UpsetFactor: 0.15},
		{Simulations: MaxSimulations + 1, UpsetFactor: 0.15},
		{Simulations: 100, UpsetFactor: -0.1},
		{Simulations: 100, UpsetFactor: 1.1},
		{Simulations: 100, UpsetFactor: math.NaN()},
	}

	for _, tc := range cases {
		_, err := eng.Run(context.Background(), tc)
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for %+v, got %v", tc, err)
		}
	}
}

func TestRunContextCanceled(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = eng.Run(ctx, Request{Simulations: 10000, UpsetFactor: 0.15})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestRunConcurrentSafety(t *testing.T) {
	t.Parallel()

	eng, err := NewDefaultEngine()
	if err != nil {
		t.Fatalf("NewDefaultEngine(): %v", err)
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, err := eng.Run(context.Background(), Request{
				Simulations: 2000,
				UpsetFactor: 0.15,
				Seed:        uint64(id + 1),
				Workers:     2,
			})
			if err != nil {
				t.Errorf("concurrent Run(%d) failed: %v", id, err)
			}
		}(i)
	}
	wg.Wait()
}

func BenchmarkSimulateSingleIteration(b *testing.B) {
	eng, err := NewDefaultEngine()
	if err != nil {
		b.Fatalf("NewDefaultEngine(): %v", err)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	var tallies [TeamCount]teamTally

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		eng.simulateOne(rng, DefaultUpsetFactor, &tallies)
	}
}

func BenchmarkRun10000(b *testing.B) {
	eng, err := NewDefaultEngine()
	if err != nil {
		b.Fatalf("NewDefaultEngine(): %v", err)
	}
	req := Request{
		Simulations: DefaultSimulations,
		UpsetFactor: DefaultUpsetFactor,
		Seed:        99,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := eng.Run(context.Background(), req); err != nil {
			b.Fatalf("Run(): %v", err)
		}
	}
}

func assertNear(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s: got %.4f, want %.4f (+/- %.4f)", name, got, want, tol)
	}
}
