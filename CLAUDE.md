# CLAUDE.md — Engineering Guidelines for `blitz-k8s`

This document defines the strict architectural, coding, testing, and operational rules for `blitz-k8s` (`github.com/Jos3Vitor34/blitz-k8s`). All contributors and AI coding agents (Antigravity, Claude Code) must follow these rules without exception.

---

## 1. Language & Documentation Policy

- **Code & Technical Artifacts (Strictly English):** All Go source code, package/type/variable/function names, comments, log messages, error strings, commit messages, Kubernetes/Helm manifests, `Makefile`, `SPEC.md`, and `CLAUDE.md` MUST be written in clear, idiomatic **technical English**.
- **Bilingual Root READMEs (Synchronized):**
  - `README.md`: English (international standard).
  - `README.pt-BR.md`: Brazilian Portuguese (for Brazilian recruiters and engineers).
  - Both files MUST keep cross-links at the top and stay synchronized whenever features, CLI flags, Make targets, or architecture details change.
  - Keep them short: details belong in `docs/` (English only), such as `docs/development.md` and `docs/live-checks.md`.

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
  - Reseed the worker's generator per 256-iteration chunk from the run seed and the chunk index, never from the worker index: seeded results must not depend on the worker count.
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

Run these checks locally before committing or marking a sprint complete. The `Makefile` wraps them (run `make help`); CI runs the same targets.

```bash
make check           # fmt-check, vet, golangci-lint, race tests (coverage >= 80%), helm-lint, helm-test
make vuln            # govulncheck: no reachable vulnerability in dependencies or the Go stdlib
make bench           # fails unless BenchmarkSimulateSingleIteration reports 0 allocs/op
make helm-validate   # kubeconform on the default, canary and monitoring profiles
make docker-build docker-size   # engine + loadgen images; engine must stay < 15 MB
make e2e             # Kind cluster -> deploy -> in-cluster smoke test
```

For changes to the chart, scaling behavior or the load generator, also run the live checks on Kind: `make verify-hpa` and `make verify-canary` (acceptance criteria 6 and 7). For changes to metrics, the ServiceMonitor or the Grafana dashboard, run `make demo` (or `make verify-monitoring` on a running cluster, acceptance criterion 9) and look at the dashboard under load.

**Tools on the Windows dev machine:** `make` (ezwinports), `kind` v0.33.0 and `helm` v3.22.2 are installed; run `make` from Git Bash (recipes use `sh`, and the Makefile exports `MSYS_NO_PATHCONV=1`). Install `helm` from the official release archive, not with `go install`: a `go install` build lacks the release ldflags, assumes Kubernetes v1.20, and rejects the chart's `kubeVersion: >=1.23.0-0`.

**Race detector on Windows:** `-race` requires cgo and a C compiler, and the Windows dev machine has no `gcc`. `make check` therefore runs `test-docker` on Windows (`hack/test.sh` inside `golang:$(GO_VERSION)`) and `test` everywhere else. Keep `GO_VERSION` (Makefile and Dockerfile), `GOLANG_DIGEST` and the `go` directive in `go.mod` on the same patch release. Never skip the race check: run it in Docker or rely on CI (Linux).

**Line endings:** `core.autocrlf=true` checks files out with CRLF. `.gitattributes` keeps `*.sh`, `*.go` and `Makefile` on LF (scripts run in Linux containers, `gofmt` treats CRLF as unformatted); `hack/test-helm.sh` strips CRLF from rendered templates.

**Kube context:** cluster targets always pass `--context kind-$(CLUSTER)`; never rely on the current kubectl context, since other contexts on this machine may point at real clusters.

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
