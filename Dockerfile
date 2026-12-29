# syntax=docker/dockerfile:1

# GO_VERSION must satisfy the `go` directive in go.mod: the official images set
# GOTOOLCHAIN=local, so an older toolchain fails instead of auto-upgrading.
# The pinned dependencies (prometheus/client_golang, golang.org/x/*) need Go >= 1.26.
ARG GO_VERSION=1.27.5
# Base images are pinned by multi-arch index digest: a rebuilt upstream tag must
# not change the build (or the < 15 MB size gate) in an unrelated change. When
# bumping GO_VERSION, update GOLANG_DIGEST with it:
#   docker buildx imagetools inspect golang:<version>-alpine
#   docker buildx imagetools inspect gcr.io/distroless/static-debian12:nonroot
ARG GOLANG_DIGEST=sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
ARG DISTROLESS_DIGEST=sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

# ---------------------------------------------------------------------------
# Builder: static, reproducible, stripped binary.
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine@${GOLANG_DIGEST} AS builder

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
FROM gcr.io/distroless/static-debian12:nonroot@${DISTROLESS_DIGEST} AS loadgen

LABEL org.opencontainers.image.title="blitz-loadgen" \
      org.opencontainers.image.description="Constant-rate load generator for blitz-engine" \
      org.opencontainers.image.source="https://github.com/Jos3Vitor34/blitz-k8s"

COPY --from=builder /out/blitz-loadgen /blitz-loadgen

USER 65532:65532

ENTRYPOINT ["/blitz-loadgen"]

# ---------------------------------------------------------------------------
# Runtime: distroless static (no shell, no package manager), non-root.
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot@${DISTROLESS_DIGEST}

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
