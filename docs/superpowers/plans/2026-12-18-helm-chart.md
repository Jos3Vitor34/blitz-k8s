# blitz-engine Helm Chart Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship the `deploy/helm/blitz-engine` Helm chart (stable + canary Deployments, Service, HPA v2, PDB, NetworkPolicy, optional ServiceMonitor) with a render test that pins every SPEC §8.2 value.

**Architecture:** One `define "blitz-engine.deployment"` helper renders a Deployment for a given track (`stable` / `canary`), so both tracks share probes, security context and resources. Mode logic (HPA vs Canary 90/10) lives in two helpers (`blitz-engine.hpaEnabled`, `blitz-engine.stableReplicas`). A POSIX test script renders the chart in both profiles and asserts on the output; `kubeconform` validates the rendered manifests against Kubernetes schemas.

**Tech Stack:** Helm chart `apiVersion: v2` (works on Helm 3 and Helm 4), `apps/v1`, `autoscaling/v2`, `policy/v1`, `networking.k8s.io/v1`, `monitoring.coreos.com/v1`. Local tooling runs in Docker (`alpine/helm:3.22.2`, `ghcr.io/yannh/kubeconform`) because the Windows dev box has no `helm`.

**Spec:** `SPEC.md` §8.2 (chart), §4.1/§4.3/§4.4 (env, probes, shutdown), `CLAUDE.md` §5.

**Out of scope (next sprint: Kind + Makefile + CI):** `deploy/kind/cluster-config.yaml`, metrics-server install/patch, `Makefile`, `.github/workflows/ci.yaml`, live HPA/canary validation on a cluster (acceptance criteria 6–8).

## Global Constraints

- Container + pod security: `runAsNonRoot: true`, `runAsUser: 65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: ["ALL"]`, `seccompProfile.type: RuntimeDefault`.
- Resources: `requests: cpu 100m / memory 64Mi`, `limits: cpu 500m / memory 128Mi`.
- Service: `ClusterIP`, port `80` → container port `8080`, port name `http`, selector shared by both tracks (`app: blitz-engine`).
- Stable: `APP_VERSION=v1-stable`, labels `app: blitz-engine`, `version: stable`; replicas `1` (HPA mode) or `9` (Canary mode).
- Canary: rendered only when `canary.enabled=true`; `APP_VERSION=v2-canary`, `version: canary`, `replicas: 1`.
- HPA `autoscaling/v2` on `blitz-engine-stable`, only when `autoscaling.enabled=true` AND `canary.enabled=false`: min `1`, max `5`, CPU `60%`, scaleUp `stabilizationWindowSeconds: 0` + policy `Pods 2 / 15s`, scaleDown `stabilizationWindowSeconds: 60`.
- PDB `policy/v1`, `minAvailable: 1`, selecting `app: blitz-engine`.
- NetworkPolicy `networking.k8s.io/v1`: `policyTypes: [Ingress, Egress]`, ingress only TCP `8080`, no egress rules.
- ServiceMonitor `monitoring.coreos.com/v1`, off by default (`serviceMonitor.enabled: false`), scrapes `/metrics` on port `http`.
- Probes: liveness `GET /healthz` on `http`, readiness `GET /readyz` on `http`.
- Release named `blitz-engine` with default values must produce Deployments named exactly `blitz-engine-stable` / `blitz-engine-canary`.
- No new Go dependencies. All text in English.

## Review Focus

1. **HPA mode must not set `spec.replicas` on the stable Deployment** — otherwise every `helm upgrade` resets the replica count the HPA chose. Test: `test_hpa_mode_omits_stable_replicas` (Task 2).
2. **Canary enabled but `autoscaling.enabled` left `true`** — a user expects 90/10, not an HPA fighting a fixed `replicas: 9`. HPA must not render and stable must get `9`. Test: `test_canary_wins_over_autoscaling` (Task 2).
3. **Stable and canary Deployment selectors must not overlap** (each includes its `version` label) while the Service selects both. Overlapping selectors make the two ReplicaSets adopt each other's pods. Test: `test_selectors_split_by_track` (Task 2).
4. **Graceful shutdown window** — the server needs 3 s drain + up to 15 s `Shutdown`; the default grace period must exceed 18 s. Test: `terminationGracePeriodSeconds: 30` asserted in `test_stable_deployment` (Task 1).
5. **Two releases in one namespace** — `app: blitz-engine` alone would make release B's Service route to release A's pods. Selectors also carry `app.kubernetes.io/instance: <release>`. Test: `test_release_isolation` (Task 1).

---

### Task 1: Chart skeleton, stable Deployment, Service, render test harness

**Files:**
- Create: `deploy/helm/blitz-engine/Chart.yaml`, `values.yaml`, `.helmignore`
- Create: `deploy/helm/blitz-engine/templates/_helpers.tpl`, `deployment-stable.yaml`, `service.yaml`, `NOTES.txt`
- Delete: `deploy/helm/blitz-engine/templates/.gitkeep`
- Test: `hack/test-helm.sh`

**Interfaces:**
- Produces (helpers in `_helpers.tpl`):
  - `blitz-engine.name` → chart name (`blitz-engine`), honours `nameOverride`.
  - `blitz-engine.fullname` → standard fullname (release name if it already contains the chart name), honours `fullnameOverride`.
  - `blitz-engine.labels` → `helm.sh/chart`, `app.kubernetes.io/name`, `app.kubernetes.io/instance`, `app.kubernetes.io/managed-by`, `app.kubernetes.io/version`, plus `app: <name>`.
  - `blitz-engine.selectorLabels` → `app: <name>`, `app.kubernetes.io/instance: <release>` (Service, PDB, NetworkPolicy, ServiceMonitor).
  - `blitz-engine.deployment` → called with `dict "root" $ "track" "stable"|"canary" "appVersion" <string> "replicas" <int or nil> "imageTag" <string>`; renders a full Deployment named `<fullname>-<track>`, selector = selectorLabels + `version: <track>`. `replicas: nil` omits the field.
- Produces (values keys): `nameOverride`, `fullnameOverride`, `image.repository` (`blitz-engine`), `image.tag` (`dev`), `image.pullPolicy` (`IfNotPresent`), `stable.appVersion` (`v1-stable`), `stable.replicas` (`1`), `service.type` (`ClusterIP`), `service.port` (`80`), `containerPort` (`8080`), `logLevel` (`info`), `simWorkers` (`0`), `terminationGracePeriodSeconds` (`30`), `resources` (Global Constraints values), `podSecurityContext`, `securityContext`, `nodeSelector`/`tolerations`/`affinity` (empty).
- Test harness `hack/test-helm.sh` (POSIX sh, runs where `helm` is on PATH — locally inside `alpine/helm`): functions `render <args...>` (whole `helm template blitz-engine deploy/helm/blitz-engine` output), `show <template> <args...>` (`--show-only templates/<template>`), `assert_contains <text> <pattern> <msg>`, `assert_not_contains`, one shell function per `test_*`, exits non-zero on first failure, prints `PASS <test>` per test. Run it with `run_test_helm` below.

Local runner (Git Bash), used in every "run" step:

```bash
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src --entrypoint sh alpine/helm:3.22.2 hack/test-helm.sh
```

- [ ] **Step 1: Write the failing tests in `hack/test-helm.sh`**

```sh
test_lint                # helm lint deploy/helm/blitz-engine succeeds
test_stable_deployment   # show deployment-stable.yaml:
                         #   name: blitz-engine-stable; image: "blitz-engine:dev"; value: "v1-stable" (APP_VERSION)
                         #   version: stable; containerPort: 8080 + name: http
                         #   path: /healthz and path: /readyz; terminationGracePeriodSeconds: 30
                         #   runAsNonRoot: true; runAsUser: 65532; readOnlyRootFilesystem: true
                         #   allowPrivilegeEscalation: false; - ALL; type: RuntimeDefault
                         #   cpu: 100m / memory: 64Mi / cpu: 500m / memory: 128Mi
                         #   automountServiceAccountToken: false
test_service             # show service.yaml: type: ClusterIP; port: 80; targetPort: http; name: http
                         #   selector has app: blitz-engine and NOT version:
test_release_isolation   # helm template other ... : names other-blitz-engine-stable,
                         #   selector contains app.kubernetes.io/instance: other
```

- [ ] **Step 2: Run to verify it fails** — Expected: `test_lint` FAIL (`Chart.yaml file is missing`).

- [ ] **Step 3: Implement Chart.yaml, values.yaml, .helmignore, `_helpers.tpl`, `deployment-stable.yaml`, `service.yaml`, `NOTES.txt`**

`Chart.yaml`: `apiVersion: v2`, `name: blitz-engine`, `type: application`, `version: 0.1.0`, `appVersion: "0.1.0"`, `kubeVersion: ">=1.23.0-0"` (autoscaling/v2 GA). `deployment-stable.yaml` is a one-liner calling `blitz-engine.deployment` with `stable.replicas` (Task 2 swaps in the mode helper). Readiness probe `periodSeconds: 5, failureThreshold: 1`; liveness `periodSeconds: 10, failureThreshold: 3`. Env: `APP_VERSION`, `LOG_LEVEL`, `SIM_WORKERS`, `PORT` (from `containerPort`). `NOTES.txt` prints the active mode and a `kubectl port-forward svc/<fullname> 8080:80` hint.

- [ ] **Step 4: Run to verify it passes** — Expected: `PASS` for all four tests.

- [ ] **Step 5: Commit** — `feat(helm): add blitz-engine chart with stable Deployment and Service`

### Task 2: Canary track and HPA v2 mode logic

**Files:**
- Create: `deploy/helm/blitz-engine/templates/deployment-canary.yaml`, `hpa.yaml`
- Modify: `_helpers.tpl` (mode helpers), `deployment-stable.yaml`, `values.yaml`, `NOTES.txt`
- Test: `hack/test-helm.sh`

**Interfaces:**
- Consumes: `blitz-engine.deployment`, `blitz-engine.fullname` (Task 1).
- Produces: `blitz-engine.hpaEnabled` → `"true"` or `""` (`autoscaling.enabled && !canary.enabled`); `blitz-engine.stableReplicas` → `canary.stableReplicas` when canary, empty when HPA, else `stable.replicas`. Values: `canary.enabled` (`false`), `canary.appVersion` (`v2-canary`), `canary.replicas` (`1`), `canary.stableReplicas` (`9`), `canary.imageTag` (`""` → falls back to `image.tag`), `autoscaling.enabled` (`true`), `autoscaling.minReplicas` (`1`), `autoscaling.maxReplicas` (`5`), `autoscaling.targetCPUUtilizationPercentage` (`60`), `autoscaling.scaleUp.pods` (`2`), `autoscaling.scaleUp.periodSeconds` (`15`), `autoscaling.scaleDown.stabilizationWindowSeconds` (`60`).

- [ ] **Step 1: Write the failing tests**

```sh
test_hpa_mode_omits_stable_replicas  # default: deployment-stable.yaml has no "replicas:"; render has no "name: blitz-engine-canary"
test_hpa                             # show hpa.yaml: apiVersion: autoscaling/v2; name: blitz-engine-stable (scaleTargetRef);
                                     #   minReplicas: 1; maxReplicas: 5; averageUtilization: 60;
                                     #   stabilizationWindowSeconds: 0; type: Pods; value: 2; periodSeconds: 15;
                                     #   stabilizationWindowSeconds: 60
test_canary_profile                  # --set canary.enabled=true --set autoscaling.enabled=false:
                                     #   stable replicas: 9; canary replicas: 1; value: "v2-canary"; version: canary;
                                     #   no "kind: HorizontalPodAutoscaler" in render
test_canary_wins_over_autoscaling    # --set canary.enabled=true only: no HPA, stable replicas: 9
test_selectors_split_by_track        # canary profile: each Deployment's matchLabels contains its own version label
test_static_replicas                 # --set autoscaling.enabled=false: stable replicas: 1, no HPA
test_canary_image_tag                # --set canary.enabled=true --set canary.imageTag=v2: canary image "blitz-engine:v2", stable "blitz-engine:dev"
```

- [ ] **Step 2: Run to verify it fails** — Expected: `test_hpa_mode_omits_stable_replicas` FAIL (stable still renders `replicas: 1`).

- [ ] **Step 3: Implement the helpers, `deployment-canary.yaml` (wrapped in `if .Values.canary.enabled`), `hpa.yaml` (wrapped in `if include "blitz-engine.hpaEnabled" .`), switch `deployment-stable.yaml` to `blitz-engine.stableReplicas`**

- [ ] **Step 4: Run to verify it passes** — Expected: all Task 1 + Task 2 tests `PASS`.

- [ ] **Step 5: Commit** — `feat(helm): add canary track and HPA v2 mode switching`

### Task 3: PodDisruptionBudget, NetworkPolicy, ServiceMonitor, schema validation

**Files:**
- Create: `deploy/helm/blitz-engine/templates/pdb.yaml`, `networkpolicy.yaml`, `servicemonitor.yaml`
- Modify: `values.yaml`
- Test: `hack/test-helm.sh`, `hack/validate-helm.sh`

**Interfaces:**
- Consumes: `blitz-engine.selectorLabels`, `blitz-engine.labels`, `blitz-engine.fullname`.
- Produces: values `podDisruptionBudget.enabled` (`true`), `podDisruptionBudget.minAvailable` (`1`), `networkPolicy.enabled` (`true`), `serviceMonitor.enabled` (`false`), `serviceMonitor.interval` (`15s`), `serviceMonitor.labels` (`{}`). `hack/validate-helm.sh <rendered.yaml>` runs kubeconform.

- [ ] **Step 1: Write the failing tests**

```sh
test_pdb              # show pdb.yaml: apiVersion: policy/v1; minAvailable: 1; app: blitz-engine
test_network_policy   # show networkpolicy.yaml: apiVersion: networking.k8s.io/v1; - Ingress; - Egress;
                      #   port: 8080; protocol: TCP; no "egress:" rules key with entries (assert "egress: []" or absent rules)
test_service_monitor  # default render has no "kind: ServiceMonitor";
                      #   --set serviceMonitor.enabled=true: apiVersion: monitoring.coreos.com/v1; port: http; path: /metrics; interval: 15s
```

- [ ] **Step 2: Run to verify it fails** — Expected: `test_pdb` FAIL (`could not find template templates/pdb.yaml`).

- [ ] **Step 3: Implement `pdb.yaml`, `networkpolicy.yaml`, `servicemonitor.yaml`; write `hack/validate-helm.sh`**

NetworkPolicy ingress has a single rule with `ports: [{protocol: TCP, port: 8080}]` and no `from` (any source, incl. Prometheus); `egress: []`.

- [ ] **Step 4: Run to verify it passes** — `hack/test-helm.sh` all `PASS`; then render the three profiles (default, canary, `serviceMonitor.enabled=true`) and validate:

```bash
MSYS_NO_PATHCONV=1 docker run --rm -v "$(pwd -W):/src:ro" -w /src --entrypoint sh alpine/helm:3.22.2 \
  -c 'helm template blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set serviceMonitor.enabled=true' \
  | MSYS_NO_PATHCONV=1 docker run --rm -i ghcr.io/yannh/kubeconform:latest -strict -summary \
    -schema-location default \
    -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json' -
```

Expected: `Summary: N resources found ... - Valid: N, Invalid: 0, Errors: 0, Skipped: 0` (repeat for the default profile).

- [ ] **Step 5: Commit** — `feat(helm): add PDB, default-deny NetworkPolicy, and optional ServiceMonitor`

### Task 4: Documentation and full verification

**Files:**
- Modify: `SPEC.md` §8.2 (selector carries `app.kubernetes.io/instance`; values keys; `terminationGracePeriodSeconds: 30`; `automountServiceAccountToken: false`; render test), `README.md`, `README.pt-BR.md` (Helm usage section for both profiles, status line), `CLAUDE.md` §6 (how to run Helm checks via Docker on Windows)

- [ ] **Step 1: Update SPEC.md first, then both READMEs in sync**
- [ ] **Step 2: Run the CLAUDE.md §6 checklist** — `go vet`, `gofmt -l .` (empty), `golangci-lint run ./...`, `go test -bench=. -benchmem ./internal/simulator/...` (`0 allocs/op`), race tests in Docker, `hack/test-helm.sh`, kubeconform. All green.
- [ ] **Step 3: Commit** — `docs: document Helm chart profiles and validation`
