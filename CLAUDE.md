# CLAUDE.md — Engineering Guidelines for `blitz-k8s`

This document defines the strict architectural, coding, testing, and operational rules for `blitz-k8s` (`github.com/Jos3Vitor34/blitz-k8s`). All contributors and AI coding agents (Antigravity, Claude Code) must follow these rules without exception.

---

## 1. Language & Documentation Policy

- **Code & Technical Artifacts (Strictly English):** All Go source code, package/type/variable/function names, comments, log messages, error strings, commit messages, Kubernetes/Helm manifests, `Makefile`, `SPEC.md`, and `CLAUDE.md` MUST be written in clear, idiomatic **technical English**.
- **Bilingual Root READMEs (Synchronized):**
  - `README.md`: English (international standard).
  - `README.pt-BR.md`: Brazilian Portuguese (for Brazilian recruiters and engineers).
  - Both files MUST keep cross-links at the top and stay synchronized whenever features, CLI flags, Make targets, or architecture details change.

---

## 2. Go Engineering Standards (Go 1.23+)

- **Stdlib-First:**
  - Use `net/http` with Go 1.22+ `ServeMux` method+path routing (`"POST /api/v1/simulate"`, `"GET /healthz"`, `"GET /readyz"`, `"GET /metrics"`). Do NOT introduce third-party HTTP routers (no Gin, Fiber, Echo, Chi).
  - Use `math/rand/v2` (`rand.NewPCG`) for pseudo-random number generation. Do NOT use legacy `math/rand` global functions.
  - Use `log/slog` with `slog.NewJSONHandler` for structured JSON logging.
  - Use `//go:embed` for `data/teams.json`. Do NOT read files from disk at runtime (the container runs with `readOnlyRootFilesystem: true` and Distroless).
- **Approved Third-Party Dependencies Only:**
  - `github.com/prometheus/client_golang` (metrics & `/metrics` handler)
  - `golang.org/x/time/rate` (rate limiting in `cmd/loadgen`)
  - `golang.org/x/sync/errgroup` (structured concurrency)
  - Avoid adding extra dependencies unless explicitly approved in `SPEC.md`.
- **Error Handling & Context:**
  - Wrap errors with `%w` (`fmt.Errorf("context: %w", err)`).
  - Never ignore errors silently; never panic inside HTTP handlers or simulation workers.
  - Always propagate `context.Context` as the first parameter in simulation, chaos sleep, and HTTP client calls.

---

## 3. Performance & Concurrency Rules (`internal/simulator`)

- **Zero Allocations in the Hot Path:**
  - Pre-allocate fixed-size arrays/slices per worker (`[32]Team`, `[32]float64`, `[32]teamTally`).
  - Never allocate slices, maps, or strings inside the per-iteration Monte Carlo loop.
  - Each worker MUST instantiate its own `math/rand/v2.Rand` (`rand.NewPCG`) to eliminate lock contention.
- **Cooperative Cancellation:**
  - Check `ctx.Err()` every 256 iterations inside each worker loop and return immediately if canceled.
- **Benchmarks Required:**
  - Maintain `BenchmarkSimulateSingleIteration` and `BenchmarkRun` in `internal/simulator/simulator_test.go`.
  - Verify `0 allocs/op` on single-iteration benchmarks with `go test -bench=. -benchmem ./internal/simulator/...`.

---

## 4. HTTP Server & Graceful Shutdown Contract (`cmd/server`, `internal/httpapi`)

- **Version Propagation:**
  - Read `APP_VERSION` from environment (default `"v1-stable"`).
  - Attach `X-App-Version: <APP_VERSION>` to **every** HTTP response via middleware.
  - Attach `app_version` label to Prometheus metrics and `log/slog` logger.
- **Strict Graceful Shutdown Sequence:**
  1. Listen for `syscall.SIGTERM` and `os.Interrupt` using `signal.NotifyContext`.
  2. Immediately set readiness `atomic.Bool` to `false` so `GET /readyz` returns `503 Service Unavailable`.
  3. Sleep for **3 seconds** before calling `server.Shutdown` so Kubernetes EndpointSlices/kube-proxy stop routing traffic to the pod.
  4. Call `server.Shutdown(shutdownCtx)` with a **15-second** timeout to drain in-flight requests.
  5. Never skip the 3-second readiness drain window.
- **Prometheus Isolation (`internal/telemetry`):**
  - Always create an isolated `prometheus.NewRegistry()` and register `collectors.NewGoCollector()`, `collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})`, and app metrics.
  - Serve `/metrics` via `promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg})`.
  - Never use `prometheus.MustRegister` on the global default registry (prevents duplicate registration panics in parallel tests).

---

## 5. Container, Kubernetes & Helm Rules (`Dockerfile`, `deploy/`)

- **Container Hardening:**
  - Multi-stage `Dockerfile`: `CGO_ENABLED=0 GOOS=linux`, `-trimpath -ldflags="-s -w"`, runtime base `gcr.io/distroless/static-debian12:nonroot`.
  - Final image must be `< 15 MB` and run as non-root `UID 65532`.
- **Kubernetes Manifests (`deploy/helm/blitz-engine`):**
  - Enforce `SecurityContext`: `runAsNonRoot: true`, `runAsUser: 65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: ["ALL"]`, `seccompProfile.type: RuntimeDefault`.
  - Enforce resource budgets: `requests: 100m / 64Mi`, `limits: 500m / 128Mi`.
  - Use `autoscaling/v2` for HPA (`minReplicas: 1`, `maxReplicas: 5`, `60%` CPU, `scaleUp` max 2 pods/15s, `scaleDown` `stabilizationWindowSeconds: 60`).
  - Use `networking.k8s.io/v1` for default-deny `NetworkPolicy` allowing ingress on TCP `8080`.
  - Use `policy/v1` for `PodDisruptionBudget` (`minAvailable: 1`).
  - Canary 90/10 mode: `blitz-engine-stable` (`v1-stable`, 9 replicas) and `blitz-engine-canary` (`v2-canary`, 1 replica) behind the same `Service` selector (`app: blitz-engine`).

---

## 6. Verification Checklist Before Finishing Any Task

Run these checks locally before committing or marking a sprint complete:

```bash
# Unit tests with race detector and coverage
go test -race -cover ./...

# Hot-path allocation verification
go test -bench=. -benchmem ./internal/simulator/...

# Static analysis & formatting
gofmt -s -w .
go vet ./...
golangci-lint run ./...

# Helm chart validation (default HPA + Canary profiles)
helm lint deploy/helm/blitz-engine
helm template blitz-engine deploy/helm/blitz-engine > /dev/null
helm template blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set autoscaling.enabled=false > /dev/null
sh hack/test-helm.sh   # render tests for every SPEC.md 8.2 value
```

**Helm on Windows:** the dev machine has no `helm` or `kubeconform`. Run them from Docker in Git Bash (keep `alpine/helm` on Helm 3):

```bash
# Render tests (includes helm lint --strict for both profiles)
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src \
  --entrypoint sh alpine/helm:3.22.2 hack/test-helm.sh

# Schema validation; repeat with --set canary.enabled=true --set autoscaling.enabled=false
# and with --set serviceMonitor.enabled=true
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src alpine/helm:3.22.2 \
  template blitz-engine deploy/helm/blitz-engine \
  | MSYS_NO_PATHCONV=1 docker run --rm -i ghcr.io/yannh/kubeconform:latest -strict -summary \
    -schema-location default \
    -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json' -
```

With `core.autocrlf=true` the templates check out with CRLF; `hack/test-helm.sh` strips it, and `.gitattributes` keeps `*.sh` on LF so scripts run in Linux containers.

**Race detector on Windows:** `-race` requires cgo and a C compiler. The Windows dev machine has no `gcc`, so `go test -race` fails there with `-race requires cgo`. Run it in a Linux container instead (the Debian-based `golang` image ships `gcc`; Alpine does not). From Git Bash:

```bash
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src \
  -e GOFLAGS=-buildvcs=false golang:1.27 go test -race -cover ./...
```

`MSYS_NO_PATHCONV=1` stops Git Bash from rewriting `/src`, `pwd -W` gives Docker a Windows path, and `-buildvcs=false` skips VCS stamping (`.git` is not needed in the read-only mount). Keep the image tag in sync with the Dockerfile's `GO_VERSION`. Never skip the race check because of this: run it in Docker or rely on CI (Linux).

---

## 7. Working With `SPEC.md`

- `SPEC.md` is the source of truth for API contracts, JSON schemas, CLI flags, metrics, and Kubernetes resource specifications.
- If an implementation change alters any contract, update `SPEC.md` first, then code, then `README.md` and `README.pt-BR.md`.

---

## 8. Agent Tooling: Superpowers, Context7 & GitHub

AI agents SHOULD use the tooling below when the task calls for it. These rules never override sections 1–7: project rules win over any skill or tool default.

### 8.1 Superpowers Skills (process discipline)

Invoke the matching skill (via the `Skill` tool) before starting the corresponding kind of work:

| Situation | Skill |
| :--- | :--- |
| Designing a new feature, endpoint, chart, or sprint scope with open questions | `superpowers:brainstorming` |
| Multi-step sprint (e.g., Helm chart, Kind + CI pipeline) | `superpowers:writing-plans`, then `superpowers:executing-plans` |
| Implementing a feature or fixing a bug in Go code | `superpowers:test-driven-development` |
| Failing test, race report, flaky benchmark, or unexpected runtime behavior | `superpowers:systematic-debugging` |
| Before claiming a task or sprint is done | `superpowers:verification-before-completion` (run the section 6 checklist and show its output) |
| Reviewing finished work or handling review feedback | `superpowers:requesting-code-review` / `superpowers:receiving-code-review` |
| Work is complete and must be integrated (merge, PR, cleanup) | `superpowers:finishing-a-development-branch` |

Skip a skill only when it clearly does not apply (e.g., a one-line typo fix); when in doubt, invoke it.

### 8.2 Context7 (up-to-date library documentation)

- Before writing or changing code that uses a library API, check current docs with Context7: call `resolve-library-id` first, then `query-docs` with the resolved ID and the version pinned in `go.mod`.
- This applies especially to `prometheus/client_golang`, `golang.org/x/time/rate`, `golang.org/x/sync/errgroup`, Helm, Kubernetes API versions (`autoscaling/v2`, `policy/v1`, `networking.k8s.io/v1`, `monitoring.coreos.com/v1`), Kind, Docker/BuildKit, and GitHub Actions.
- Not needed for the Go standard library basics, general concepts, or edits that only reuse APIs already present in the code.
- If Context7 has no match (e.g., `golang.org/x/time` is not indexed), read the module source in `$(go env GOMODCACHE)` at the exact version from `go.mod` instead of relying on memory.

### 8.3 GitHub (`github` MCP server & `gh` CLI)

- Use the `github` MCP tools (`mcp__github__*`) or the `gh` CLI for repository operations on `Jos3Vitor34/blitz-k8s`: issues, pull requests, PR reviews/comments, CI status, and file lookups.
- `main` only receives changes through a GitHub pull request — never by a direct commit, a local `git merge` + push, or a force push. This is a strict project convention with no exceptions.
- Workflow: create a `feat/*` / `fix/*` branch from `main` → commit → push → `gh pr create --base main` → review (`/code-review`) and green CI (once `ci.yaml` exists) → merge on GitHub → delete the branch.
- Agents never merge a pull request on their own initiative: the user merges, or explicitly asks the agent to. If the user asks for a local merge into `main`, point out this rule and offer the PR flow instead.
- Commit and push only when the user asks. Before opening a PR, run the section 6 checklist; PR descriptions are written in English and summarize contract changes (`SPEC.md`) and README updates.
- Never commit secrets (`.env`, credentials, `.claude/settings.local.json`) or build output (`bin/`, `*.exe`).
- Before posting `@mentions` in issues or PRs, make sure they refer to real GitHub logins; wrap placeholders and code in backticks.
