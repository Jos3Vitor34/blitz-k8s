# syntax=docker/dockerfile:1

# GO_VERSION must satisfy the `go` directive in go.mod: the official images set
# GOTOOLCHAIN=local, so an older toolchain fails instead of auto-upgrading.
# The pinned dependencies (prometheus/client_golang, golang.org/x/*) need Go >= 1.26.
ARG GO_VERSION=1.27

# ---------------------------------------------------------------------------
# Builder: static, reproducible, stripped binary.
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

# Download modules in a separate layer so source edits keep the module cache.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download && go mod verify

COPY cmd/ cmd/
COPY data/ data/
COPY internal/ internal/

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -buildid=" -o /out/blitz-engine ./cmd/server && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -buildid=" -o /out/blitz-loadgen ./cmd/loadgen

# ---------------------------------------------------------------------------
# Load generator image (`docker build --target loadgen`), used to drive load
# from inside the cluster. It comes before the engine stage so a plain
# `docker build` still produces the engine image.
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot AS loadgen

LABEL org.opencontainers.image.title="blitz-loadgen" \
      org.opencontainers.image.description="Constant-rate load generator for blitz-engine" \
      org.opencontainers.image.source="https://github.com/Jos3Vitor34/blitz-k8s"

COPY --from=builder /out/blitz-loadgen /blitz-loadgen

USER 65532:65532

ENTRYPOINT ["/blitz-loadgen"]

# ---------------------------------------------------------------------------
# Runtime: distroless static (no shell, no package manager), non-root.
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="blitz-engine" \
      org.opencontainers.image.description="NFL Monte Carlo season and playoff simulation engine" \
      org.opencontainers.image.source="https://github.com/Jos3Vitor34/blitz-k8s"

COPY --from=builder /out/blitz-engine /blitz-engine

# 65532 is the distroless "nonroot" user; numeric form lets runAsNonRoot verify it.
USER 65532:65532

ENV PORT=8080 \
    APP_VERSION=v1-stable \
    LOG_LEVEL=info

EXPOSE 8080

ENTRYPOINT ["/blitz-engine"]
