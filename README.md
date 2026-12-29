# blitz-k8s

**English** | [Português (Brasil)](./README.pt-BR.md)

[![CI](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml)
[![Security](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/security.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/security.yaml)
[![Release](https://img.shields.io/github/v/release/Jos3Vitor34/blitz-k8s)](https://github.com/Jos3Vitor34/blitz-k8s/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/Jos3Vitor34/blitz-k8s?logo=go)](./go.mod)
[![Coverage](https://img.shields.io/badge/coverage-%E2%89%A5%2080%25-brightgreen)](#tests-quality-and-cicd)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](./LICENSE)

An NFL season simulator in concurrent Go that gives Kubernetes real work to scale. It simulates thousands of seasons per request to estimate each team's Super Bowl odds, and shows autoscaling, canary releases and monitoring under measured load.

![Grafana during a load test: pods go from 1 to 5, p95 latency drops and the pods go back to 1](./docs/images/autoscaling.gif)

*A real 2-minute load test on a local cluster, sped up. One pod saturates, the autoscaler goes from 1 to 5 pods, p95 latency falls from about 2.2 s to 25 ms, and the pods go back to 1 when the load stops.*

## The problem and the solution

Most Kubernetes demos deploy an application that has nothing to scale: the YAML is there, but nobody sees the autoscaler make a decision. This project starts from a workload that needs CPU, and proves each behavior with a check anyone can run again.

- **Real CPU work:** each request runs up to 250,000 Monte Carlo simulations, so load turns into CPU and CPU turns into new pods.
- **Evidence, not promises:** one command drives load until the pods scale, and another measures the canary's share of the traffic. Both fail if the result is wrong.
- **Zero cost:** everything runs on a laptop with Kind, with no cloud account, database or credential.

## Architecture and data flow

```mermaid
flowchart LR
    loadgen["blitz-loadgen<br/>constant-rate CLI"] -->|"POST /api/v1/simulate"| svc["Service"]
    subgraph pods["blitz-engine pods"]
        stable["stable pods<br/>v1-stable"]
        canary["canary pod<br/>v2-canary"]
    end
    svc --> stable
    svc -->|"about 10%, canary mode"| canary
    metrics["metrics-server"] -->|CPU| hpa["HPA v2<br/>1 to 5 pods, 60% CPU"] -->|scales| stable
    pods -->|metrics| prom["Prometheus"] --> grafana["Grafana<br/>dashboard"]
```

Inside a request, the work is split into fixed chunks and spread over the workers:

```mermaid
flowchart LR
    req["Request<br/>N simulations, seed"] --> check["Validate limits"] --> split["Split into chunks<br/>of 256 seasons"]
    split --> w1["Worker 1"] --> merge["Merge tallies"]
    split --> w2["Worker 2"] --> merge
    split --> wn["Worker n"] --> merge
    merge --> res["Odds for 32 teams<br/>JSON"]
```

| Technology | Why it is here |
| :--- | :--- |
| **Go** (standard library `net/http`, `log/slog`) | Cheap goroutines for CPU-bound work and a static binary under 15 MB, with no web framework |
| **Kubernetes, Helm** | One chart with two profiles: autoscaling and canary 90/10 |
| **Distroless, non-root** | No shell or package manager in the image; read-only filesystem and no Linux capabilities |
| **Prometheus, Grafana** | Application metrics next to the autoscaler's decisions, on an [importable dashboard](./deploy/helm/blitz-engine/dashboards/blitz-engine.json) |
| **Kind** | A real 3-node cluster on a laptop and in CI, at no cost |
| **GitHub Actions** | Runs the same `make` targets used locally |

## Technical decisions and trade-offs

**Why does the HPA scale on CPU and not on requests per second?**
The work is pure computation, so CPU already measures the load, and only `metrics-server` is needed. The cost is reaction time: about 25 to 30 seconds from the first request to the first scaling decision. For a service that waits on a database, CPU would be the wrong signal.

**Why split the canary by pod count and not with a service mesh?**
Nine stable pods and one canary pod behind the same Service give about 90/10 with nothing else to install. In exchange, the split moves in steps of one pod, and it cannot be combined with the HPA. `kube-proxy` also balances connections, not requests, so the measurement opens a new connection per request.

**Why is there no database?**
The 32 teams and their ratings are embedded in the binary. Any pod can answer any request, so scaling is just adding pods. Changing a rating requires a new release.

**Why seed each chunk of work and not each worker?**
The first version gave each worker its own random sequence, so the same `seed` returned different odds on machines with different CPU counts. Seeding by chunk makes the result identical on a laptop and on a pod limited to half a CPU, at a cost of about 6% on 24 threads and nothing measurable on 2.

**Why wait 3 seconds before shutting down?**
Kubernetes removes a pod from the Service and sends `SIGTERM` at the same time, so new requests still arrive for a moment. The server first reports itself as not ready, keeps answering for 3 seconds, and only then finishes the requests in flight.

**What does the model simplify?**
For the regular season, it draws each team's strength instead of playing 17 games with a schedule and tie-breakers; the playoffs are played game by game. A season costs about 1 µs, which allows many simulations per request, but the odds illustrate the method and are not a forecast.

## Quick start

**Only the API** (needs Docker):

```bash
docker run --rm --read-only -p 8080:8080 ghcr.io/jos3vitor34/blitz-engine:1.0.0

# In another terminal
curl -s -X POST localhost:8080/api/v1/simulate \
  -H 'Content-Type: application/json' \
  -d '{"simulations":20000,"seed":42}'
```

The answer lists the 32 teams by Super Bowl odds. With `seed` 42, the first one is:

```json
{
  "team_id": "KC",
  "name": "Kansas City Chiefs",
  "conference": "AFC",
  "division": "West",
  "elo": 1690,
  "playoff_pct": 89.55,
  "division_win_pct": 66.45,
  "conference_win_pct": 23.95,
  "super_bowl_win_pct": 13.78
}
```

**The whole demo**, as in the GIF (needs Docker, [Kind](https://kind.sigs.k8s.io/), Helm 3, `kubectl` and GNU `make`; on Windows, use Git Bash):

```bash
git clone https://github.com/Jos3Vitor34/blitz-k8s.git && cd blitz-k8s
make demo           # images, cluster, Prometheus, Grafana and the release (about 3 minutes)
make grafana        # dashboard at http://localhost:3000, read-only and without login

# In another terminal
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000 --concurrency 32 --keepalive=false"

make kind-down      # delete the cluster
```

There is no `.env` to fill in: every setting has a default, and the project uses no credentials.

| Endpoint | Purpose |
| :--- | :--- |
| `POST /api/v1/simulate` | Runs 1 to 250,000 simulations. Optional: `upset_factor` (how often underdogs win), `seed`, `chaos_ms` (extra latency for tests) |
| `GET /healthz`, `GET /readyz` | Liveness and readiness probes |
| `GET /metrics` | Prometheus metrics |

The full contract is in [`SPEC.md`](./SPEC.md); other ways to run and configure the project are in the [development guide](./docs/development.md).

## Tests, quality and CI/CD

```bash
make check          # formatting, vet, lint, race tests, coverage and Helm chart tests
make bench          # benchmarks; fails if a simulation allocates memory
make verify-hpa     # live: load scales the pods out, then back to 1
make verify-canary  # live: measures the 90/10 split
```

Every pull request must pass:

- **Code:** `golangci-lint`, tests with the race detector, at least 80% coverage, and the zero-allocation benchmark.
- **Security:** `govulncheck` and CodeQL, which also run weekly.
- **Chart:** Helm lint, 16 render tests and schema validation.
- **Deployment:** image under 15 MB and a smoke test on a new Kind cluster.

A version tag publishes `amd64` and `arm64` images to GHCR, with an SBOM, and creates the GitHub Release.

| Measured | Result |
| :--- | :--- |
| One simulated season | about 1 µs, **0 allocations** |
| 10,000 seasons on 24 threads | about 1.1 ms |
| Autoscaling | 1 → 5 pods in about 1 minute; back to 1 within 2 minutes after the load stops |
| Load test in the GIF | 4,405 requests, 0 errors; p95 from 2.2 s with 1 pod to about 25 ms with 5 |
| Canary 90/10 | 3,015 requests: 88.9% stable, 11.1% canary, 0 errors |
| Image size | 14.94 MB |

Measured on an Intel Core Ultra 9 275HX, with the cluster on Kind. The raw output is in [`docs/live-checks.md`](./docs/live-checks.md).

## Roadmap

- [ ] Prometheus alerts and a latency objective (SLO) on the dashboard
- [ ] Finer latency buckets: below 5 ms, today's percentiles are estimates
- [ ] Automatic canary promotion and rollback based on metrics
- [ ] Limit on concurrent simulations per pod, with `429` when it is full

## Documentation

- [`SPEC.md`](./SPEC.md): API, metrics, chart and acceptance criteria
- [`docs/development.md`](./docs/development.md): running from source, load generator, Helm profiles and releases
- [`docs/live-checks.md`](./docs/live-checks.md): raw output of the live checks
- [`SECURITY.md`](./SECURITY.md): how to report a vulnerability, and what the project protects
- [`CHANGELOG.md`](./CHANGELOG.md): release notes
- [`CLAUDE.md`](./CLAUDE.md): engineering rules followed by contributors and AI agents

## License

[MIT](./LICENSE)
