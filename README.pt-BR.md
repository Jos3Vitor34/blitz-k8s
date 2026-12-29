# blitz-k8s

[English](./README.md) | **Português (Brasil)**

[![CI](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/ci.yaml)
[![Security](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/security.yaml/badge.svg?branch=main)](https://github.com/Jos3Vitor34/blitz-k8s/actions/workflows/security.yaml)
[![Release](https://img.shields.io/github/v/release/Jos3Vitor34/blitz-k8s)](https://github.com/Jos3Vitor34/blitz-k8s/releases)
[![Versão do Go](https://img.shields.io/github/go-mod/go-version/Jos3Vitor34/blitz-k8s?logo=go)](./go.mod)
[![Cobertura](https://img.shields.io/badge/cobertura-%E2%89%A5%2080%25-brightgreen)](#testes-qualidade-e-cicd)
[![Licença: MIT](https://img.shields.io/badge/licen%C3%A7a-MIT-blue)](./LICENSE)

Um simulador de temporadas da NFL em Go concorrente que dá ao Kubernetes trabalho de verdade para escalar. Ele simula milhares de temporadas por requisição para estimar a chance de cada time ganhar o Super Bowl, e mostra autoscaling, canary e monitoramento sob carga medida.

![Grafana durante um teste de carga: os pods vão de 1 a 5, a latência p95 cai e os pods voltam para 1](./docs/images/autoscaling.gif)

*Um teste de carga real de 2 minutos num cluster local, acelerado. Um pod satura, o autoscaler vai de 1 a 5 pods, a latência p95 cai de cerca de 2,2 s para 25 ms, e os pods voltam para 1 quando a carga para.*

## O problema e a solução

A maioria das demos de Kubernetes sobe uma aplicação que não tem o que escalar: o YAML está lá, mas ninguém vê o autoscaler tomar uma decisão. Este projeto parte de uma carga que precisa de CPU e prova cada comportamento com uma verificação que qualquer pessoa pode repetir.

- **Trabalho real de CPU:** cada requisição roda até 250.000 simulações Monte Carlo, então a carga vira CPU e a CPU vira novos pods.
- **Evidência, não promessa:** um comando gera carga até os pods escalarem, e outro mede a fatia de tráfego do canary. Os dois falham se o resultado estiver errado.
- **Custo zero:** tudo roda num notebook com Kind, sem conta em nuvem, banco de dados ou credencial.

## Arquitetura e fluxo de dados

```mermaid
flowchart LR
    loadgen["blitz-loadgen<br/>CLI de taxa constante"] -->|"POST /api/v1/simulate"| svc["Service"]
    subgraph pods["Pods do blitz-engine"]
        stable["pods stable<br/>v1-stable"]
        canary["pod canary<br/>v2-canary"]
    end
    svc --> stable
    svc -->|"cerca de 10%, modo canary"| canary
    metrics["metrics-server"] -->|CPU| hpa["HPA v2<br/>1 a 5 pods, 60% de CPU"] -->|escala| stable
    pods -->|"métricas"| prom["Prometheus"] --> grafana["Grafana<br/>dashboard"]
```

Dentro de uma requisição, o trabalho é dividido em blocos fixos e distribuído entre os workers:

```mermaid
flowchart LR
    req["Requisição<br/>N simulações, seed"] --> check["Valida limites"] --> split["Divide em blocos<br/>de 256 temporadas"]
    split --> w1["Worker 1"] --> merge["Soma os resultados"]
    split --> w2["Worker 2"] --> merge
    split --> wn["Worker n"] --> merge
    merge --> res["Chances dos 32 times<br/>JSON"]
```

| Tecnologia | Por que está aqui |
| :--- | :--- |
| **Go** (biblioteca padrão `net/http`, `log/slog`) | Goroutines baratas para trabalho de CPU e um binário estático com menos de 15 MB, sem framework web |
| **Kubernetes, Helm** | Um chart com dois perfis: autoscaling e canary 90/10 |
| **Distroless, non-root** | Imagem sem shell nem gerenciador de pacotes; filesystem somente leitura e nenhuma capability do Linux |
| **Prometheus, Grafana** | Métricas da aplicação ao lado das decisões do autoscaler, num [dashboard importável](./deploy/helm/blitz-engine/dashboards/blitz-engine.json) |
| **Kind** | Um cluster real de 3 nós no notebook e no CI, sem custo |
| **GitHub Actions** | Roda os mesmos comandos `make` usados localmente |

## Decisões técnicas e trade-offs

**Por que o HPA escala por CPU e não por requisições por segundo?**
O trabalho é puro cálculo, então a CPU já mede a carga, e basta o `metrics-server`. O custo é o tempo de reação: cerca de 25 a 30 segundos entre a primeira requisição e a primeira decisão de escalar. Para um serviço que espera por um banco de dados, CPU seria o sinal errado.

**Por que dividir o canary pelo número de pods e não com um service mesh?**
Nove pods stable e um canary atrás do mesmo Service dão cerca de 90/10 sem instalar mais nada. Em troca, a divisão muda em passos de um pod e não pode ser combinada com o HPA. Além disso, o `kube-proxy` balanceia conexões, não requisições, então a medição abre uma conexão nova por requisição.

**Por que não há banco de dados?**
Os 32 times e seus ratings ficam embutidos no binário. Qualquer pod responde qualquer requisição, então escalar é só adicionar pods. Mudar um rating exige uma nova release.

**Por que a seed vale por bloco de trabalho e não por worker?**
A primeira versão dava a cada worker sua própria sequência aleatória, então a mesma `seed` retornava chances diferentes em máquinas com quantidades diferentes de CPU. Com a seed por bloco, o resultado é idêntico num notebook e num pod limitado a meia CPU, ao custo de cerca de 6% com 24 threads e nada mensurável com 2.

**Por que esperar 3 segundos antes de desligar?**
O Kubernetes tira o pod do Service e envia o `SIGTERM` ao mesmo tempo, então ainda chegam requisições novas por um instante. O servidor primeiro avisa que não está pronto, continua respondendo por 3 segundos e só então termina as requisições em andamento.

**O que o modelo simplifica?**
Na temporada regular, ele sorteia a força de cada time em vez de jogar 17 partidas com tabela e critérios de desempate; os playoffs são disputados jogo a jogo. Uma temporada custa cerca de 1 µs, o que permite muitas simulações por requisição, mas as chances ilustram o método e não são uma previsão.

## Como rodar localmente

**Só a API** (precisa de Docker):

```bash
docker run --rm --read-only -p 8080:8080 ghcr.io/jos3vitor34/blitz-engine:1.0.0

# Em outro terminal
curl -s -X POST localhost:8080/api/v1/simulate \
  -H 'Content-Type: application/json' \
  -d '{"simulations":20000,"seed":42}'
```

A resposta lista os 32 times pela chance de ganhar o Super Bowl. Com a `seed` 42, o primeiro é:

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

**A demo completa**, como no GIF (precisa de Docker, [Kind](https://kind.sigs.k8s.io/), Helm 3, `kubectl` e GNU `make`; no Windows, use o Git Bash):

```bash
git clone https://github.com/Jos3Vitor34/blitz-k8s.git && cd blitz-k8s
make demo           # imagens, cluster, Prometheus, Grafana e a release (cerca de 3 minutos)
make grafana        # dashboard em http://localhost:3000, somente leitura e sem login

# Em outro terminal
make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000 --concurrency 32 --keepalive=false"

make kind-down      # apaga o cluster
```

Não há `.env` para preencher: toda configuração tem um valor padrão, e o projeto não usa credenciais.

| Endpoint | Para que serve |
| :--- | :--- |
| `POST /api/v1/simulate` | Roda de 1 a 250.000 simulações. Opcionais: `upset_factor` (frequência de zebras), `seed`, `chaos_ms` (latência extra para testes) |
| `GET /healthz`, `GET /readyz` | Probes de liveness e readiness |
| `GET /metrics` | Métricas do Prometheus |

O contrato completo está no [`SPEC.md`](./SPEC.md); outras formas de rodar e configurar o projeto estão no [guia de desenvolvimento](./docs/development.md) (em inglês).

## Testes, qualidade e CI/CD

```bash
make check          # formatação, vet, lint, testes com race, cobertura e testes do chart Helm
make bench          # benchmarks; falha se uma simulação alocar memória
make verify-hpa     # ao vivo: a carga escala os pods e depois eles voltam para 1
make verify-canary  # ao vivo: mede a divisão 90/10
```

Todo pull request precisa passar por:

- **Código:** `golangci-lint`, testes com o detector de race, no mínimo 80% de cobertura e o benchmark de zero alocações.
- **Segurança:** `govulncheck` e CodeQL, que também rodam toda semana.
- **Chart:** lint do Helm, 16 testes de renderização e validação de schema.
- **Deploy:** imagem com menos de 15 MB e um smoke test num cluster Kind novo.

Uma tag de versão publica as imagens `amd64` e `arm64` no GHCR, com SBOM, e cria a GitHub Release.

| Medição | Resultado |
| :--- | :--- |
| Uma temporada simulada | cerca de 1 µs, **0 alocações** |
| 10.000 temporadas em 24 threads | cerca de 1,1 ms |
| Autoscaling | 1 → 5 pods em cerca de 1 minuto; volta para 1 em até 2 minutos após o fim da carga |
| Teste de carga do GIF | 4.405 requisições, 0 erros; p95 de 2,2 s com 1 pod para cerca de 25 ms com 5 |
| Canary 90/10 | 3.015 requisições: 88,9% stable, 11,1% canary, 0 erros |
| Tamanho da imagem | 14,94 MB |

Medido num Intel Core Ultra 9 275HX, com o cluster no Kind. A saída bruta está em [`docs/live-checks.md`](./docs/live-checks.md).

## Roadmap

- [ ] Alertas no Prometheus e um objetivo de latência (SLO) no dashboard
- [ ] Faixas de latência mais finas: abaixo de 5 ms, os percentis de hoje são estimativas
- [ ] Promoção e rollback automáticos do canary com base nas métricas
- [ ] Limite de simulações simultâneas por pod, com `429` quando estiver cheio

## Documentação

- [`SPEC.md`](./SPEC.md): API, métricas, chart e critérios de aceitação
- [`docs/development.md`](./docs/development.md): rodar a partir do código, gerador de carga, perfis do Helm e releases
- [`docs/live-checks.md`](./docs/live-checks.md): saída bruta das verificações ao vivo
- [`SECURITY.md`](./SECURITY.md): como reportar uma vulnerabilidade e o que o projeto protege
- [`CHANGELOG.md`](./CHANGELOG.md): notas de versão
- [`CLAUDE.md`](./CLAUDE.md): regras de engenharia seguidas por contribuidores e agentes de IA

## Licença

[MIT](./LICENSE)
