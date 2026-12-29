package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"sort"
	"time"

	"github.com/Jos3Vitor34/blitz-k8s/data"
	"golang.org/x/sync/errgroup"
)

const (
	// TeamCount is the fixed number of NFL teams supported by the simulator.
	TeamCount = 32
	// ConferenceCount is the number of NFL conferences (AFC, NFC).
	ConferenceCount = 2
	// DivisionsPerConference is the number of divisions per conference.
	DivisionsPerConference = 4
	// TeamsPerDivision is the number of teams per division.
	TeamsPerDivision = 4

	DefaultSimulations = 10000
	MinSimulations     = 1
	MaxSimulations     = 250000

	DefaultUpsetFactor = 0.15
	MinUpsetFactor     = 0.0
	MaxUpsetFactor     = 1.0

	baseSeasonSigma  = 75.0
	upsetSeasonSigma = 225.0
	eloScaleBase     = 400.0

	// chunkSize is the number of iterations that share one PRNG stream. It is
	// also how often a worker checks for cancellation.
	chunkSize = 256
)

// ErrInvalidRequest indicates that a simulation request contains out-of-range parameters.
var ErrInvalidRequest = errors.New("invalid simulation request")

// Team represents an NFL franchise and its baseline Elo rating.
type Team struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Conference string  `json:"conference"`
	Division   string  `json:"division"`
	Elo        float64 `json:"elo"`
}

// Request configures a Monte Carlo simulation run. A zero Seed draws a random
// one; any other Seed gives the same results whatever the number of Workers.
type Request struct {
	Simulations int
	UpsetFactor float64
	Seed        uint64
	Workers     int
}

// TeamResult holds the aggregated simulation probabilities for a single team.
type TeamResult struct {
	TeamID           string  `json:"team_id"`
	Name             string  `json:"name"`
	Conference       string  `json:"conference"`
	Division         string  `json:"division"`
	Elo              float64 `json:"elo"`
	PlayoffPct       float64 `json:"playoff_pct"`
	DivisionWinPct   float64 `json:"division_win_pct"`
	ConferenceWinPct float64 `json:"conference_win_pct"`
	SuperBowlWinPct  float64 `json:"super_bowl_win_pct"`
}

// Report contains the aggregated outcome of a Monte Carlo run.
type Report struct {
	Simulations int
	UpsetFactor float64
	Duration    time.Duration
	Workers     int
	Results     []TeamResult
}

type teamTally struct {
	playoffs    uint64
	divisions   uint64
	conferences uint64
	superBowls  uint64
}

// Engine executes concurrent NFL season and playoff Monte Carlo simulations.
// Engine is safe for concurrent use by multiple goroutines after construction.
type Engine struct {
	teams     [TeamCount]Team
	divisions [ConferenceCount][DivisionsPerConference][TeamsPerDivision]int
}

// NewDefaultEngine constructs an Engine from the embedded data/teams.json dataset.
func NewDefaultEngine() (*Engine, error) {
	return NewEngine(data.TeamsJSON)
}

// NewEngine constructs and validates an Engine from raw JSON team definitions.
func NewEngine(raw []byte) (*Engine, error) {
	var parsed []Team
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode teams dataset: %w", err)
	}
	if len(parsed) != TeamCount {
		return nil, fmt.Errorf("expected %d teams, got %d", TeamCount, len(parsed))
	}

	var e Engine
	var divCounts [ConferenceCount][DivisionsPerConference]int
	seenIDs := make(map[string]struct{}, TeamCount)

	for i, t := range parsed {
		if t.ID == "" || t.Name == "" {
			return nil, fmt.Errorf("team at index %d has empty id or name", i)
		}
		if _, dup := seenIDs[t.ID]; dup {
			return nil, fmt.Errorf("duplicate team id %q", t.ID)
		}
		seenIDs[t.ID] = struct{}{}

		confIdx, ok := conferenceIndex(t.Conference)
		if !ok {
			return nil, fmt.Errorf("team %q has unknown conference %q", t.ID, t.Conference)
		}
		divIdx, ok := divisionIndex(t.Division)
		if !ok {
			return nil, fmt.Errorf("team %q has unknown division %q", t.ID, t.Division)
		}

		slot := divCounts[confIdx][divIdx]
		if slot >= TeamsPerDivision {
			return nil, fmt.Errorf("division %s %s has more than %d teams", t.Conference, t.Division, TeamsPerDivision)
		}

		e.teams[i] = t
		e.divisions[confIdx][divIdx][slot] = i
		divCounts[confIdx][divIdx]++
	}

	for c := range ConferenceCount {
		for d := range DivisionsPerConference {
			if divCounts[c][d] != TeamsPerDivision {
				return nil, fmt.Errorf("incomplete division (conference=%d division=%d): got %d teams", c, d, divCounts[c][d])
			}
		}
	}

	return &e, nil
}

// Run executes req.Simulations Monte Carlo iterations across a worker pool.
func (e *Engine) Run(ctx context.Context, req Request) (Report, error) {
	if err := validateRequest(req); err != nil {
		return Report{}, err
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}

	start := time.Now()

	workers := req.Workers
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	if workers < 1 {
		workers = 1
	}
	chunks := (req.Simulations + chunkSize - 1) / chunkSize
	if workers > chunks {
		workers = chunks
	}

	seed := req.Seed
	if seed == 0 {
		seed = rand.Uint64()
	}

	workerTallies := make([][TeamCount]teamTally, workers)

	g, gctx := errgroup.WithContext(ctx)
	for w := range workers {
		g.Go(func() error {
			pcg := rand.NewPCG(0, 0) // reseeded at the start of every chunk
			rng := rand.New(pcg)
			tallies := &workerTallies[w]
			for chunk := w; chunk < chunks; chunk += workers {
				if err := gctx.Err(); err != nil {
					return err
				}
				pcg.Seed(chunkSeed(seed, chunk))
				for range min(chunkSize, req.Simulations-chunk*chunkSize) {
					e.simulateOne(rng, req.UpsetFactor, tallies)
				}
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return Report{}, err
	}

	var total [TeamCount]teamTally
	for w := range workers {
		for t := range TeamCount {
			total[t].playoffs += workerTallies[w][t].playoffs
			total[t].divisions += workerTallies[w][t].divisions
			total[t].conferences += workerTallies[w][t].conferences
			total[t].superBowls += workerTallies[w][t].superBowls
		}
	}

	invN := 100.0 / float64(req.Simulations)
	results := make([]TeamResult, TeamCount)
	for i := range TeamCount {
		team := e.teams[i]
		results[i] = TeamResult{
			TeamID:           team.ID,
			Name:             team.Name,
			Conference:       team.Conference,
			Division:         team.Division,
			Elo:              team.Elo,
			PlayoffPct:       round2(float64(total[i].playoffs) * invN),
			DivisionWinPct:   round2(float64(total[i].divisions) * invN),
			ConferenceWinPct: round2(float64(total[i].conferences) * invN),
			SuperBowlWinPct:  round2(float64(total[i].superBowls) * invN),
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].SuperBowlWinPct != results[j].SuperBowlWinPct {
			return results[i].SuperBowlWinPct > results[j].SuperBowlWinPct
		}
		if results[i].PlayoffPct != results[j].PlayoffPct {
			return results[i].PlayoffPct > results[j].PlayoffPct
		}
		return results[i].TeamID < results[j].TeamID
	})

	return Report{
		Simulations: req.Simulations,
		UpsetFactor: req.UpsetFactor,
		Duration:    time.Since(start),
		Workers:     workers,
		Results:     results,
	}, nil
}

// chunkSeed derives the PCG state of one chunk from the run seed. It depends on
// the chunk index and never on the worker, so a seeded run gives the same
// results for any worker count. The odd multipliers spread consecutive indexes
// over the whole state space, and no two chunks of a run share a state.
func chunkSeed(seed uint64, chunk int) (uint64, uint64) {
	return seed + uint64(chunk)*0x9e3779b97f4a7c15, seed ^ (uint64(chunk+1) * 0xbf58476d1ce4e5b9)
}

// simulateOne executes a single full NFL season + 14-team playoff bracket
// using exclusively stack-allocated fixed-size arrays (0 heap allocations).
func (e *Engine) simulateOne(rng *rand.Rand, upsetFactor float64, tallies *[TeamCount]teamTally) {
	var seasonStrength [TeamCount]float64
	seasonSigma := baseSeasonSigma + upsetFactor*upsetSeasonSigma
	for i := range TeamCount {
		seasonStrength[i] = e.teams[i].Elo + rng.NormFloat64()*seasonSigma
	}

	eloScale := eloScaleBase * (1.0 + upsetFactor*2.0)

	var confChamps [ConferenceCount]int
	for c := range ConferenceCount {
		var divWinners [DivisionsPerConference]int
		var wildCardPool [12]int
		wcCount := 0

		for d := range DivisionsPerConference {
			divTeams := e.divisions[c][d]
			bestTeam := divTeams[0]
			bestStrength := seasonStrength[bestTeam]

			for slot := 1; slot < TeamsPerDivision; slot++ {
				cand := divTeams[slot]
				if seasonStrength[cand] > bestStrength {
					wildCardPool[wcCount] = bestTeam
					wcCount++
					bestTeam = cand
					bestStrength = seasonStrength[cand]
				} else {
					wildCardPool[wcCount] = cand
					wcCount++
				}
			}

			divWinners[d] = bestTeam
			tallies[bestTeam].divisions++
		}

		// Insertion sort the 4 division winners descending by regular-season strength (seeds 1..4).
		for i := 1; i < DivisionsPerConference; i++ {
			key := divWinners[i]
			keyStr := seasonStrength[key]
			j := i - 1
			for j >= 0 && seasonStrength[divWinners[j]] < keyStr {
				divWinners[j+1] = divWinners[j]
				j--
			}
			divWinners[j+1] = key
		}

		// Select top 3 wild card teams descending by regular-season strength (seeds 5..7).
		var seeds [7]int
		seeds[0] = divWinners[0]
		seeds[1] = divWinners[1]
		seeds[2] = divWinners[2]
		seeds[3] = divWinners[3]

		for k := range 3 {
			bestPos := k
			bestStr := seasonStrength[wildCardPool[k]]
			for j := k + 1; j < wcCount; j++ {
				if seasonStrength[wildCardPool[j]] > bestStr {
					bestPos = j
					bestStr = seasonStrength[wildCardPool[j]]
				}
			}
			wildCardPool[k], wildCardPool[bestPos] = wildCardPool[bestPos], wildCardPool[k]
			seeds[4+k] = wildCardPool[k]
		}

		for s := range 7 {
			tallies[seeds[s]].playoffs++
		}

		// Wild Card Round (Seed 1 has a bye): 2v7, 3v6, 4v5.
		w1Seed := e.playSeedMatch(seeds[1], 1, seeds[6], 6, eloScale, rng)
		w2Seed := e.playSeedMatch(seeds[2], 2, seeds[5], 5, eloScale, rng)
		w3Seed := e.playSeedMatch(seeds[3], 3, seeds[4], 4, eloScale, rng)

		// Divisional Round re-seeding: Seed 1 plays lowest remaining seed (highest seed index).
		var lowestSeed, otherA, otherB int
		if w1Seed >= w2Seed && w1Seed >= w3Seed {
			lowestSeed, otherA, otherB = w1Seed, w2Seed, w3Seed
		} else if w2Seed >= w1Seed && w2Seed >= w3Seed {
			lowestSeed, otherA, otherB = w2Seed, w1Seed, w3Seed
		} else {
			lowestSeed, otherA, otherB = w3Seed, w1Seed, w2Seed
		}

		d1Team := e.playMatch(seeds[0], seeds[lowestSeed], eloScale, rng)
		d2Team := e.playMatch(seeds[otherA], seeds[otherB], eloScale, rng)

		// Conference Championship.
		champ := e.playMatch(d1Team, d2Team, eloScale, rng)
		tallies[champ].conferences++
		confChamps[c] = champ
	}

	// Super Bowl: AFC Champion vs NFC Champion.
	sbWinner := e.playMatch(confChamps[0], confChamps[1], eloScale, rng)
	tallies[sbWinner].superBowls++
}

func (e *Engine) playSeedMatch(teamA, seedA, teamB, seedB int, eloScale float64, rng *rand.Rand) int {
	if e.playMatch(teamA, teamB, eloScale, rng) == teamA {
		return seedA
	}
	return seedB
}

func (e *Engine) playMatch(teamA, teamB int, eloScale float64, rng *rand.Rand) int {
	eloDiff := e.teams[teamB].Elo - e.teams[teamA].Elo
	winProbA := 1.0 / (1.0 + math.Pow(10.0, eloDiff/eloScale))
	if rng.Float64() < winProbA {
		return teamA
	}
	return teamB
}

func validateRequest(req Request) error {
	if req.Simulations < MinSimulations || req.Simulations > MaxSimulations {
		return fmt.Errorf("%w: simulations must be between %d and %d", ErrInvalidRequest, MinSimulations, MaxSimulations)
	}
	if math.IsNaN(req.UpsetFactor) || math.IsInf(req.UpsetFactor, 0) || req.UpsetFactor < MinUpsetFactor || req.UpsetFactor > MaxUpsetFactor {
		return fmt.Errorf("%w: upset_factor must be between %.1f and %.1f", ErrInvalidRequest, MinUpsetFactor, MaxUpsetFactor)
	}
	return nil
}

func conferenceIndex(conf string) (int, bool) {
	switch conf {
	case "AFC":
		return 0, true
	case "NFC":
		return 1, true
	default:
		return 0, false
	}
}

func divisionIndex(div string) (int, bool) {
	switch div {
	case "East":
		return 0, true
	case "North":
		return 1, true
	case "South":
		return 2, true
	case "West":
		return 3, true
	default:
		return 0, false
	}
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
