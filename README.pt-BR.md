# blitz-k8s

[English](./README.md) | **Português (Brasil)**

[![CI](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/Jos3Vitor34/blitz-k8s)](https://github.com/Jos3Vitor34/blitz-k8s/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](https://go.dev/)
[![Kubernetes](https://img.shields.io/badge/Kubernetes-Kind%20%2F%20Helm%20v3-326CE5?logo=kubernetes)](https://kubernetes.io/)
[![Prometheus](https://img.shields.io/badge/Observability-Prometheus-E6522C?logo=prometheus)](https://prometheus.io/)

> Um **Motor de Simulação Monte Carlo da Temporada e Playoffs da NFL** cloud-native, enxuto e de custo zero, construído em **Go concorrente** para demonstrar **Auto-Scaling Horizontal no Kubernetes (HPA v2)**, **Canary Deployments (90/10)**, **hardening com Distroless** e **observabilidade com Prometheus**.

---

## Visão Geral da Arquitetura

O `blitz-k8s` é composto por dois binários em Go e uma topologia Kubernetes/Helm com rigor de produção:

1. **`blitz-engine` (`cmd/server`)** — API HTTP stateless construída com a biblioteca padrão `net/http` do Go:
   - Worker pool concorrente (`internal/simulator`) com geradores `math/rand/v2` (PCG) por worker, zero alocações desnecessárias no hot path e cancelamento cooperativo via `context.Context`.
   - Os 32 times da NFL e seus ratings Elo embutidos no binário via `//go:embed` (`data/teams.json`) — sem banco de dados ou filesystem gravável.
   - Variância controlada (`upset_factor` / Fator Zebra) e injeção opcional de latência (`chaos_ms`) para validar resiliência e auto-scaling.
   - Graceful shutdown completo: `/readyz` muda imediatamente para `503` ao receber `SIGTERM`, aguarda janela de 3 segundos para drenagem dos Endpoints do Kubernetes e finaliza requisições em voo com timeout de 15 segundos.
   - Registry isolado do Prometheus (`internal/telemetry`) expondo taxa de requisições, histogramas de latência, throughput de simulações e gauge de requisições ativas.

2. **`blitz-loadgen` (`cmd/loadgen`)** — Gerador de carga CLI concorrente:
   - Controle de taxa constante com `golang.org/x/time/rate` e pool limitado de workers.
   - Relatório consolidado no terminal com total de requisições, taxa de sucesso/erro, percentis de latência (`p50`, `p95`, `p99`) e distribuição percentual por versão via header `X-App-Version` (`v1-stable` vs. `v2-canary`).

```text
                       ┌──────────────────────┐
                       │    blitz-loadgen     │
                       │  (CLI rate-limited)  │
                       └──────────┬───────────┘
                                  │ HTTP POST /api/v1/simulate
                                  ▼
                       ┌──────────────────────┐
                       │   K8s Service :80    │
                       │  (app: blitz-engine) │
                       └────┬────────────┬────┘
                    90%     │            │     10%
            ┌───────────────┘            └───────────────┐
            ▼                                            ▼
┌────────────────────────┐                   ┌────────────────────────┐
│  blitz-engine-stable   │                   │  blitz-engine-canary   │
│  APP_VERSION=v1-stable │                   │  APP_VERSION=v2-canary │
│  HPA v2 (1..5) / 9 rep │                   │  1 réplica             │
└───────────┬────────────┘                   └───────────┬────────────┘
            └─────────────────────┬──────────────────────┘
                                  ▼
                       ┌──────────────────────┐
                       │  Prometheus /metrics │
                       │   (ServiceMonitor)   │
                       └──────────────────────┘
```

---

## Stack Tecnológica e Padrões Cloud-Native

- **Go 1.27:** `net/http` (roteamento nativo), `math/rand/v2`, `embed`, `log/slog`, `os/signal`, `prometheus/client_golang`, `golang.org/x/time/rate`, `golang.org/x/sync/errgroup`.
- **Hardening de Container:** `Dockerfile` multi-stage (`CGO_ENABLED=0`) sobre `gcr.io/distroless/static-debian12:nonroot` (imagens base fixadas por digest, `UID 65532`, `< 15 MB`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`).
- **Kubernetes & Helm v3:** Cluster local `kind` multi-node (1 control-plane + 2 workers) com `metrics-server`, `HPA v2` (`autoscaling/v2`), `PodDisruptionBudget`, `NetworkPolicy` default-deny, modo Canary 90/10, `ServiceMonitor` e um dashboard Grafana pronto para importar.
- **CI/CD:** `Makefile` completo + GitHub Actions executando `golangci-lint`, `go test -race -cover ./...`, `helm lint`, `govulncheck`, CodeQL e smoke test em cluster `kind` efêmero; tags de versão publicam imagens multi-arch no GHCR e uma GitHub Release.

---

## Endpoints da API

| Método | Rota | Descrição |
| :--- | :--- | :--- |
| `POST` | `/api/v1/simulate` | Executa `N` simulações Monte Carlo da NFL (`1..250000`, padrão `10000`) com `upset_factor` e `chaos_ms` opcionais |
| `GET` | `/healthz` | Liveness probe (`200 OK`) |
| `GET` | `/readyz` | Readiness probe (`200 OK`, altera imediatamente para `503` ao receber `SIGTERM`) |
| `GET` | `/metrics` | Métricas Prometheus |

Todas as respostas propagam o header `X-App-Version` (`v1-stable` ou `v2-canary`).

---

## Início Rápido

### Rodar a imagem publicada

Cada release publica imagens multi-arch (`linux/amd64`, `linux/arm64`) no GHCR, então não é preciso clonar o repositório nem instalar Go:

```bash
docker run --rm --read-only -p 8080:8080 ghcr.io/jos3vitor34/blitz-engine:1.0.0

curl -si -X POST localhost:8080/api/v1/simulate \
  -H 'Content-Type: application/json' \
  -d '{"simulations":20000,"upset_factor":0.15,"seed":42}'
```

Resposta (`results` traz os 32 times, ordenados pela chance de Super Bowl; abaixo, os dois primeiros):

```text
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-App-Version: v1-stable
X-Content-Type-Options: nosniff
```

```json
{
  "app_version": "v1-stable",
  "simulations": 20000,
  "upset_factor": 0.15,
  "duration_ms": 6.89,
  "workers": 24,
  "results": [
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
    },
    {
      "team_id": "PHI",
      "name": "Philadelphia Eagles",
      "conference": "NFC",
      "division": "East",
      "elo": 1685,
      "playoff_pct": 86.37,
      "division_win_pct": 65.35,
      "conference_win_pct": 23.31,
      "super_bowl_win_pct": 13.17
    }
  ]
}
```

A mesma `seed` retorna os mesmos `results` em qualquer máquina, seja qual for o número de `workers`; sem `seed`, cada execução é aleatória.

`GET /readyz` responde `{"status":"ready","version":"v1-stable"}` e `GET /metrics` expõe as séries `blitz_*`. A imagem do gerador de carga é `ghcr.io/jos3vitor34/blitz-loadgen:1.0.0`.

### Rodar a partir do código-fonte

```bash
# Rodar a API localmente
go run ./cmd/server

# Gerar carga (todas as flags são opcionais; valores padrão abaixo)
go run ./cmd/loadgen \
  --url http://localhost:8080/api/v1/simulate \
  --rps 50 --duration 30s --concurrency 16 \
  --simulations 10000 --upset-factor 0.15 --chaos-ms 0 --timeout 10s --keepalive=true

# Construir e rodar a imagem Distroless endurecida (14,9 MB, UID 65532)
docker build -t blitz-engine:dev .
docker run --rm --read-only -p 8080:8080 -e APP_VERSION=v2-canary blitz-engine:dev
```

O `blitz-loadgen` imprime um relatório consolidado: total de requisições, RPS efetivo, taxas de sucesso/erro (`4xx`/`5xx`/transporte), latências `min`/`p50`/`p95`/`p99`/`max` e a divisão de tráfego por `X-App-Version`. Ele termina com código `1` se nenhuma requisição tiver sucesso, podendo servir como gate em smoke tests de CI. O kube-proxy balanceia por conexão TCP, então meça o split do canary com `--keepalive=false` (uma conexão por requisição) de dentro do cluster.

> O build requer Go 1.27.5 (diretiva `go` do `go.mod`; as dependências exigem Go >= 1.26). As duas imagens base do Dockerfile são fixadas por digest multi-arch: ao trocar `GO_VERSION`, passe também `--build-arg GOLANG_DIGEST=<sha256:...>` (via `docker buildx imagetools inspect golang:<versão>-alpine`), senão o Docker continua usando o digest fixado. Para `DISTROLESS_DIGEST`, inspecione `gcr.io/distroless/static-debian12:nonroot` (veja `SPEC.md` §7).

### Helm Chart

`deploy/helm/blitz-engine` oferece dois perfis de release:

```bash
# Modo HPA (padrão): blitz-engine-stable escala de 1 a 5 pods com 60% de CPU (requer metrics-server)
helm install blitz-engine deploy/helm/blitz-engine

# Modo Canary 90/10: 9 x v1-stable + 1 x v2-canary atrás do mesmo Service (HPA desligado)
helm install blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set autoscaling.enabled=false

# Qualquer cluster, baixando a imagem publicada em vez de uma carregada localmente
helm install blitz-engine deploy/helm/blitz-engine \
  --set image.repository=ghcr.io/jos3vitor34/blitz-engine --set image.tag=1.0.0
```

Os dois perfis aplicam o security context non-root/somente leitura, requests de `100m/64Mi` e limits de `500m/128Mi`, um `PodDisruptionBudget` (`minAvailable: 1`) e uma `NetworkPolicy` default-deny (ingress apenas em TCP `8080`). `--set serviceMonitor.enabled=true` adiciona um `ServiceMonitor` do Prometheus Operator; `--set grafanaDashboard.enabled=true` adiciona o dashboard Grafana como um `ConfigMap` para o sidecar do Grafana; `--set canary.imageTag=<tag>` publica outro build no canary.

```bash
make helm-lint helm-test helm-validate   # lint, testes de renderização, validação de schema com kubeconform
```

---

## Desempenho e Cobertura de Testes

Medido com `go test -bench=. -benchmem ./internal/simulator/` (Go 1.27.5, Intel Core Ultra 9 275HX, 24 threads) e `go test -cover ./...`:

| Benchmark | Tempo | Memória |
| :--- | :--- | :--- |
| `BenchmarkSimulateSingleIteration` (uma temporada regular + playoffs) | ~0,9–1,1 µs/op | 0 B/op, **0 allocs/op** |
| `BenchmarkRun10000` (10.000 temporadas em 24 workers) | ~1,0–1,2 ms/op | 32 KB/op, 82 allocs/op (preparação dos workers a cada execução, nenhuma por iteração) |

O `make bench`, que também roda no CI, falha se o benchmark de uma iteração não reportar `0 allocs/op`.

| Pacote | Cobertura | O que os testes cobrem |
| :--- | :--- | :--- |
| `internal/telemetry` | 100,0% | Registry isolado, nomes e labels das métricas |
| `internal/simulator` | 92,5% | Invariantes de probabilidade (32 times, chances somam 100%), resultados com seed idênticos para qualquer número de workers, validação, cancelamento, segurança concorrente |
| `internal/httpapi` | 86,3% | Validação das requisições, contrato JSON, `X-App-Version`, probes, métricas |
| `cmd/loadgen` | 81,3% | Percentis, split por `X-App-Version`, classificação de erros, cancelamento, flags, modos de keep-alive |
| `cmd/server` | 54,2% | Graceful shutdown sobre um listener real: readiness muda na hora, novas conexões continuam sendo atendidas durante a janela de drenagem, a requisição em voo termina, o timeout do shutdown retorna erro (`main`/`run` só ligam o processo) |

Todos os pacotes também passam no `go test -race` (no CI, e via `make test-docker` em máquinas sem cgo).

---

## Cluster Kind, Makefile e Verificações ao Vivo

Pré-requisitos: Docker, `kind` v0.33.0, `helm` v3.22.2, `kubectl`, GNU `make` e Go 1.27. No Windows, rode o `make` pelo Git Bash. `make help` lista todos os targets.

```bash
make check                       # gofmt, vet, golangci-lint, testes com race, lint + testes do Helm
make vuln                        # govulncheck: vulnerabilidades conhecidas que o código alcança
make e2e                         # build das imagens -> cluster Kind (1 control-plane + 2 workers, metrics-server)
                                 # -> carga das imagens -> deploy Helm (modo HPA) -> smoke test dentro do cluster
make demo                        # um comando: imagens -> cluster -> Prometheus + Grafana -> release
make grafana                     # abre o dashboard em http://localhost:3000 (somente leitura, sem login)
make verify-monitoring           # ao vivo: Prometheus coleta todos os pods, Grafana entrega o dashboard
make verify-hpa                  # ao vivo: a carga faz o HPA passar de 1 réplica e depois voltar para 1
make verify-canary               # ao vivo: modo Canary 90/10, mede o split por X-App-Version
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000"   # carga avulsa dentro do cluster
make kind-down                   # apaga o cluster
```

Todo target de cluster usa explicitamente o contexto `kind-blitz`, nunca o contexto atual do kubectl. O smoke test e a carga rodam em pods dentro do cluster: passam pelo Service e pela NetworkPolicy como tráfego real, e o `kube-proxy` distribui as requisições entre todos os pods (um `port-forward` fixaria um único pod).

### Prometheus e Grafana

O `make demo` instala o [`kube-prometheus-stack`](https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-prometheus-stack) (enxuto, para rodar num notebook) junto com a release. Com o `make grafana` aberto, rode `make verify-hpa` ou `make verify-canary` em outro terminal e veja os pods escalarem ou o tráfego se dividir.

O dashboard mostra requisições por versão, pods prontos em comparação com o que o HPA pede, CPU em comparação com a meta do HPA, latência p50/p95/p99, temporadas simuladas por segundo, divisão do tráfego por versão e requisições com falha. Para usá-lo no seu próprio Grafana, importe o [`deploy/helm/blitz-engine/dashboards/blitz-engine.json`](./deploy/helm/blitz-engine/dashboards/blitz-engine.json) em **Dashboards → New → Import** e escolha a fonte de dados, o namespace e o serviço no topo. Os painéis de pods e do HPA precisam do `kube-state-metrics`.

**Medido no Kind (kindest/node v1.37.0, 2026-12-19):**

| Verificação | Resultado |
| :--- | :--- |
| Tamanho da imagem | `blitz-engine` 14,94 MB (camadas descomprimidas), limite de 15 MB |
| Scale-out do HPA | 40 rps × 20.000 simulações: CPU de 471–500% do request; desired 3 após ~32s, 3 pods em ~48s (a verificação passa e para a carga); o desired já tinha chegado a 5 (máximo), então 5 pods vieram em ~59s |
| Scale-down do HPA | carga parada → CPU volta a 1% em ~42s → janela de estabilização de 60s → 1 pod ~105s após o fim da carga |
| Canary 90/10 | 3.015 requisições a 50 rps com `--keepalive=false`: 90,05% `v1-stable` / 9,95% `v2-canary`, 0 erros, p50 1,73 ms |

<details>
<summary>Saída real: <code>make verify-hpa</code> (2026-12-19)</summary>

```text
$ make verify-hpa
waiting for a 1-replica baseline
t=   0s  replicas=1  desired=0  cpu=?%
load started: pod blitz-loadgen-hpa-1797687713-1961, 40 rps x 20000 simulations
t=   0s  replicas=1  desired=0  cpu=?%
t=   5s  replicas=1  desired=0  cpu=?%
t=  11s  replicas=1  desired=0  cpu=?%
t=  16s  replicas=1  desired=1  cpu=1%
t=  21s  replicas=1  desired=1  cpu=1%
t=  26s  replicas=1  desired=1  cpu=1%
t=  32s  replicas=1  desired=3  cpu=471%
t=  37s  replicas=1  desired=3  cpu=471%
t=  42s  replicas=1  desired=3  cpu=471%
t=  48s  replicas=3  desired=5  cpu=500%
PASS scale-out: replicas above 1
load stopped; waiting for scale-down (stabilization window 60s)
t=  48s  replicas=3  desired=5  cpu=500%
t=  54s  replicas=3  desired=5  cpu=500%
t=  59s  replicas=5  desired=5  cpu=250%
t=  64s  replicas=5  desired=5  cpu=250%
t=  69s  replicas=5  desired=5  cpu=250%
t=  75s  replicas=5  desired=5  cpu=70%
t=  80s  replicas=5  desired=5  cpu=70%
t=  85s  replicas=5  desired=5  cpu=70%
t=  90s  replicas=5  desired=5  cpu=1%
t=  96s  replicas=5  desired=5  cpu=1%
t= 101s  replicas=5  desired=5  cpu=1%
t= 106s  replicas=5  desired=5  cpu=1%
t= 111s  replicas=5  desired=5  cpu=1%
t= 116s  replicas=5  desired=5  cpu=1%
t= 122s  replicas=5  desired=5  cpu=1%
t= 127s  replicas=5  desired=5  cpu=1%
t= 133s  replicas=5  desired=5  cpu=1%
t= 138s  replicas=5  desired=1  cpu=1%
t= 143s  replicas=5  desired=1  cpu=1%
t= 148s  replicas=5  desired=1  cpu=1%
t= 153s  replicas=1  desired=1  cpu=1%
PASS scale-down: back to 1 replica
VERIFY-HPA OK
```

</details>

<details>
<summary>Saída real: <code>make verify-canary</code> (2026-12-19)</summary>

```text
$ make verify-canary
endpoints ready: 10/10

blitz-loadgen report
====================
Target         POST http://blitz-engine/api/v1/simulate
Payload        simulations=1000 upset_factor=0.15 chaos_ms=0
Concurrency    16 workers
Keep-alive     off
Duration       59.98s (planned 1m0s)
Requests       3015
Achieved RPS   50.26 (target 50.00)
Success (2xx)  3015 (100.00%)
Errors         0 (0.00%)  [4xx=0 5xx=0 transport=0 other=0]

Latency (ms)
  min   p50   p95   p99   max   mean
  1.15  1.73  2.54  2.99  4.77  1.86

Status codes
  200  3015

Traffic split by X-App-Version
  v1-stable  2715   90.05%  ####################################
  v2-canary  300     9.95%  ####
PASS canary share 9.95% within [6%, 14%]
VERIFY-CANARY OK
```

</details>

O CI (`.github/workflows/ci.yaml`) roda lint, testes com race + o gate de zero alocações no benchmark, as verificações do Helm, e então constrói `blitz-engine:ci`, aplica o limite de 15 MB e faz o smoke test em um cluster Kind novo. As verificações ao vivo de HPA e canary ficam locais: levam minutos e precisam de uma máquina ociosa para medir o escalonamento por CPU.

O `.github/workflows/security.yaml` roda `govulncheck` e CodeQL em todo pull request, na `main` e semanalmente, e o Dependabot propõe atualizações dos módulos Go e das GitHub Actions.

Enviar uma tag `v*.*.*` dispara o `.github/workflows/release.yaml`: ele constrói as duas imagens para `linux/amd64` e `linux/arm64`, publica no GHCR (tags `<versão>`, `<major>.<minor>` e `latest`, com atestado de SBOM) e cria a GitHub Release a partir da seção correspondente do [`CHANGELOG.md`](./CHANGELOG.md).

---

## Documentação do Projeto

- [`SPEC.md`](./SPEC.md) — Especificação técnica completa (contratos de API, schemas JSON, métricas Prometheus, Kubernetes/Helm e critérios de aceitação).
- [`CLAUDE.md`](./CLAUDE.md) — Guia de arquitetura e regras de engenharia para implementação consistente.
- [`data/teams.json`](./data/teams.json) — Dataset embutido com os 32 times da NFL e ratings Elo.
- [`CHANGELOG.md`](./CHANGELOG.md) — Notas de versão.
- [`SECURITY.md`](./SECURITY.md) — Como reportar uma vulnerabilidade, escopo e práticas de segurança.

---

## Status

> Concluído: motor de simulação em Go, servidor HTTP com graceful shutdown, telemetria Prometheus, `blitz-loadgen`, imagem Docker Distroless, Helm Chart (perfis HPA v2 e Canary 90/10), cluster Kind com verificações ao vivo de HPA e canary, `Makefile`, pipeline de CI no GitHub Actions e releases versionadas com imagens multi-arch no GHCR.

---

## Licença

[MIT](./LICENSE)
