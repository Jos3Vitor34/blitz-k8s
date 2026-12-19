# blitz-k8s

[English](./README.md) | **Português (Brasil)**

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
- **Kubernetes & Helm v3:** Cluster local `kind` multi-node (1 control-plane + 2 workers) com `metrics-server`, `HPA v2` (`autoscaling/v2`), `PodDisruptionBudget`, `NetworkPolicy` default-deny, modo Canary 90/10 e `ServiceMonitor`.
- **CI/CD:** `Makefile` completo + GitHub Actions executando `golangci-lint`, `go test -race -cover ./...`, `helm lint` e smoke test em cluster `kind` efêmero.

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

> O build requer Go 1.27 (diretiva `go` do `go.mod`; as dependências exigem Go >= 1.26). As duas imagens base do Dockerfile são fixadas por digest multi-arch: ao trocar `GO_VERSION`, passe também `--build-arg GOLANG_DIGEST=<sha256:...>` (via `docker buildx imagetools inspect golang:<versão>-alpine`), senão o Docker continua usando o digest fixado. Para `DISTROLESS_DIGEST`, inspecione `gcr.io/distroless/static-debian12:nonroot` (veja `SPEC.md` §7).

### Helm Chart

`deploy/helm/blitz-engine` oferece dois perfis de release:

```bash
# Modo HPA (padrão): blitz-engine-stable escala de 1 a 5 pods com 60% de CPU (requer metrics-server)
helm install blitz-engine deploy/helm/blitz-engine

# Modo Canary 90/10: 9 x v1-stable + 1 x v2-canary atrás do mesmo Service (HPA desligado)
helm install blitz-engine deploy/helm/blitz-engine --set canary.enabled=true --set autoscaling.enabled=false
```

Os dois perfis aplicam o security context non-root/somente leitura, requests de `100m/64Mi` e limits de `500m/128Mi`, um `PodDisruptionBudget` (`minAvailable: 1`) e uma `NetworkPolicy` default-deny (ingress apenas em TCP `8080`). `--set serviceMonitor.enabled=true` adiciona um `ServiceMonitor` do Prometheus Operator; `--set canary.imageTag=<tag>` publica outro build no canary.

```bash
make helm-lint helm-test helm-validate   # lint, testes de renderização, validação de schema com kubeconform
```

---

## Cluster Kind, Makefile e Verificações ao Vivo

Pré-requisitos: Docker, `kind` v0.33.0, `helm` v3.22.2, `kubectl`, GNU `make` e Go 1.27. No Windows, rode o `make` pelo Git Bash. `make help` lista todos os targets.

```bash
make check                       # gofmt, vet, golangci-lint, testes com race, lint + testes do Helm
make e2e                         # build das imagens -> cluster Kind (1 control-plane + 2 workers, metrics-server)
                                 # -> carga das imagens -> deploy Helm (modo HPA) -> smoke test dentro do cluster
make verify-hpa                  # ao vivo: a carga faz o HPA passar de 1 réplica e depois voltar para 1
make verify-canary               # ao vivo: modo Canary 90/10, mede o split por X-App-Version
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000"   # carga avulsa dentro do cluster
make kind-down                   # apaga o cluster
```

Todo target de cluster usa explicitamente o contexto `kind-blitz`, nunca o contexto atual do kubectl. O smoke test e a carga rodam em pods dentro do cluster: passam pelo Service e pela NetworkPolicy como tráfego real, e o `kube-proxy` distribui as requisições entre todos os pods (um `port-forward` fixaria um único pod).

**Medido no Kind (kindest/node v1.37.0, 2026-12-18):**

| Verificação | Resultado |
| :--- | :--- |
| Tamanho da imagem | `blitz-engine` 14,94 MB (camadas descomprimidas), limite de 15 MB |
| Scale-out do HPA | 40 rps × 20.000 simulações: CPU de 349–500% do request; desired 3 após ~30s, 3 pods em ~47s (a verificação passa e para a carga); o desired já tinha chegado a 5 (máximo), então 5 pods vieram em ~57s |
| Scale-down do HPA | carga parada → CPU volta a 1% em ~40s → janela de estabilização de 60s → 1 pod ~104s após o fim da carga |
| Canary 90/10 | 3.015 requisições a 50 rps com `--keepalive=false`: 90,22% `v1-stable` / 9,78% `v2-canary`, 0 erros, p50 1,8 ms |

O CI (`.github/workflows/ci.yaml`) roda lint, testes com race + o gate de zero alocações no benchmark, as verificações do Helm, e então constrói `blitz-engine:ci`, aplica o limite de 15 MB e faz o smoke test em um cluster Kind novo. As verificações ao vivo de HPA e canary ficam locais: levam minutos e precisam de uma máquina ociosa para medir o escalonamento por CPU.

---

## Documentação do Projeto

- [`SPEC.md`](./SPEC.md) — Especificação técnica completa (contratos de API, schemas JSON, métricas Prometheus, Kubernetes/Helm e critérios de aceitação).
- [`CLAUDE.md`](./CLAUDE.md) — Guia de arquitetura e regras de engenharia para implementação consistente.
- [`data/teams.json`](./data/teams.json) — Dataset embutido com os 32 times da NFL e ratings Elo.

---

## Status

> Concluído: motor de simulação em Go, servidor HTTP com graceful shutdown, telemetria Prometheus, `blitz-loadgen`, imagem Docker Distroless, Helm Chart (perfis HPA v2 e Canary 90/10), cluster Kind com verificações ao vivo de HPA e canary, `Makefile` e pipeline de CI no GitHub Actions.
