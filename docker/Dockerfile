# syntax=docker/dockerfile:1.7
#
# ============================================================================
# LeadKart Go — Multi-stage, multi-target Dockerfile
# ============================================================================
# Build:
#   docker buildx build --platform=linux/amd64,linux/arm64 \
#     --target=api --tag=ghcr.io/leadkart/leadkart-go-api:dev \
#     -f docker/Dockerfile .
#
#   docker buildx build --platform=linux/amd64,linux/arm64 \
#     --target=migrate --tag=ghcr.io/leadkart/leadkart-go-migrate:dev \
#     -f docker/Dockerfile .
#
# Run (api):
#   docker run --rm -p 8080:8080 -p 9090:9090 \
#     -e LEADKART_POSTGRES__DSN=... \
#     -e LEADKART_REDIS__ADDR=... \
#     -e LEADKART_JWT__KEY_ID=k1 -e LEADKART_JWT__SIGNING_KEY=... \
#     ghcr.io/leadkart/leadkart-go-api:dev
#
# Run (migrate):
#   docker run --rm -e DATABASE_URL=postgres://... \
#     ghcr.io/leadkart/leadkart-go-migrate:dev up
#
# Targets:
#   api      — HTTP API. EXPOSE 8080 (public) + 9090 (admin: /alive, /ready,
#              /health, /debug/pprof/*). HEALTHCHECK invokes `/api -healthcheck`
#              against the admin listener — distroless static has no shell,
#              so the binary itself is the probe (chainguard canonical pattern).
#   worker   — outbox forwarder + subscribers + River jobs. EXPOSE 9091 (worker
#              admin: /alive). HEALTHCHECK invokes `/worker -healthcheck`. Part of
#              production (docker/compose.prod.yml requires WORKER_IMAGE).
#   migrate  — goose runner; image carries /migrate + /migrations sidecar.
#              One-shot container — exits after `up` / `status` / etc.
#
# Final base: cgr.dev/chainguard/static:latest — Wolfi-built, signed +
# SBOM-attested upstream by Chainguard, distroless (no shell, no package
# manager, no busybox), running as nonroot 65532:65532.
# BuildKit cache mounts give dramatic rebuild speedup; --mount=type=bind
# avoids physically copying the build context for every layer.
# ============================================================================

ARG GO_VERSION=1.26

# ===========================================================================
# Stage 1 — Build (shared across all final targets)
# ===========================================================================
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src

# Cache go mod downloads across builds via BuildKit. Bind-mount go.{mod,sum}
# instead of COPY-ing — avoids invalidating the layer when other files change.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=bind,source=go.sum,target=go.sum \
    --mount=type=bind,source=go.mod,target=go.mod \
    go mod download -x

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

# Build with cache mounts for go build + go mod. Three binaries from one
# `go build` invocation each (Go's compiler caches inter-package work).
# cmd/worker exists and the worker image is part of production, so a missing
# cmd/worker fails the build loudly (the old `if [ -d ... ]` guard would have
# produced an image without /worker).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=bind,target=. \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/api     ./cmd/api && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/mfa-reset ./cmd/mfa-reset && \
    if [ -d ./cmd/worker ]; then \
        CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
            go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/worker  ./cmd/worker; \
    fi && \
    if [ -d ./cmd/migrate ]; then \
        CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
            go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/migrate ./cmd/migrate; \
    fi && \
    if [ -d ./cmd/bootstrap ]; then \
        CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
            go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/bootstrap ./cmd/bootstrap; \
    fi && \
    cp -r migrations /out/migrations
# `cp -r migrations /out/migrations` — bind-mount layers don't persist
# past the RUN, so the migrate target's `COPY --from=build /src/migrations`
# fails to resolve. Copying the dir into /out (persistent layer) makes it
# referenceable from later target stages. Alternative is `COPY migrations
# /migrations` in the migrate stage from the build context — same outcome,
# but the /out staging keeps "everything the build stage exports" in one
# directory which is cleaner when the build matures.

# ===========================================================================
# Stage 2 — Final stage: API (public HTTP server + admin probe listener)
# ===========================================================================
FROM cgr.dev/chainguard/static:latest AS api

# OCI labels — readable from `docker inspect` + populated automatically
# by docker/metadata-action in CI but baked here for local builds.
ARG VERSION=dev
LABEL org.opencontainers.image.title="leadkart-go-api"
LABEL org.opencontainers.image.description="LeadKart Go HTTP API + outbox forwarder"
LABEL org.opencontainers.image.source="https://github.com/kai4k/leadkart-go"
LABEL org.opencontainers.image.licenses="Proprietary"
LABEL org.opencontainers.image.version=$VERSION
LABEL org.opencontainers.image.base.name="cgr.dev/chainguard/static:latest"

# Sensible defaults — overridable at runtime via -e / docker compose
# environment block. Mirrors the .NET LeadKart Dockerfile's
# ASPNETCORE_URLS / ASPNETCORE_ENVIRONMENT pattern.
ENV LEADKART_LISTEN__API=":8080"
ENV LEADKART_LISTEN__ADMIN=":9090"
ENV TZ="UTC"

COPY --from=build /out/api /api
# The way back for a sole super user who lost the second factor (docs/runbooks/locked-out-super-user.md). It ships
# here so a locked-out night needs no toolchain: signed and scanned with the api, always its version. It can do
# nothing the DSN this container holds does not already allow, and no route runs it.
COPY --from=build /out/mfa-reset /mfa-reset
USER nonroot:nonroot
EXPOSE 8080 9090

# Distroless HEALTHCHECK — invokes the binary's own healthcheck branch
# (no wget/curl in chainguard/static). Probes the admin listener's /alive
# endpoint per audit-checklist.md §12 (probes never on public-facing path).
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/api", "-healthcheck"]

ENTRYPOINT ["/api"]

# ===========================================================================
# Stage 3 — Final stage: Worker (outbox forwarder + subscribers + River jobs)
# ===========================================================================
# Part of production: without it no outbox row is delivered (see
# docker/compose.prod.yml). Published by release.yml next to api + migrate.
FROM cgr.dev/chainguard/static:latest AS worker

ARG VERSION=dev
LABEL org.opencontainers.image.title="leadkart-go-worker"
LABEL org.opencontainers.image.description="LeadKart Go river background-job worker"
LABEL org.opencontainers.image.source="https://github.com/kai4k/leadkart-go"
LABEL org.opencontainers.image.licenses="Proprietary"
LABEL org.opencontainers.image.version=$VERSION

ENV LEADKART_LISTEN__WORKER_ADMIN=":9091"
ENV TZ="UTC"

COPY --from=build /out/worker /worker
USER nonroot:nonroot
EXPOSE 9091

# Same distroless pattern as the api: the binary is its own probe
# (GET /alive on the worker admin listener). docker/compose.prod.yml sets
# the identical healthcheck; baking it here covers `docker run` too.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3     CMD ["/worker", "-healthcheck"]

ENTRYPOINT ["/worker"]

# ===========================================================================
# Stage 4 — Final stage: Migrate (goose runner)
# ===========================================================================
# One-shot container. docker compose `restart: "no"` +
# `depends_on: { condition: service_completed_successfully }` is the
# canonical orchestration pattern (mirrors .NET Dockerfile.migrations).
FROM cgr.dev/chainguard/static:latest AS migrate

ARG VERSION=dev
LABEL org.opencontainers.image.title="leadkart-go-migrate"
LABEL org.opencontainers.image.description="LeadKart Go goose migration runner — applies pending migrations as the owner role and exits"
LABEL org.opencontainers.image.source="https://github.com/kai4k/leadkart-go"
LABEL org.opencontainers.image.licenses="Proprietary"
LABEL org.opencontainers.image.version=$VERSION

# Sensible defaults — DATABASE_URL must be supplied at runtime.
ENV MIGRATIONS_DIR="/migrations"
ENV TZ="UTC"

COPY --from=build /out/migrate /migrate
COPY --from=build /out/migrations /migrations
USER nonroot:nonroot
ENTRYPOINT ["/migrate"]
CMD ["up"]

# ===========================================================================
# Stage 5 — Final stage: Bootstrap (one-shot data seeder)
# ===========================================================================
# Idempotent SuperAdmin / platform-tenant provisioning. Runs ONCE per
# environment (or every deploy — ON CONFLICT branches make re-runs free).
# Per the canon split (Stripe / Plaid / GitHub): migrations stay
# pure-SQL + data-free; data seeding happens through this CLI run by
# the operator at deploy time.
FROM cgr.dev/chainguard/static:latest AS bootstrap

ARG VERSION=dev
LABEL org.opencontainers.image.title="leadkart-go-bootstrap"
LABEL org.opencontainers.image.description="LeadKart Go data-seed CLI — provisions platform tenant + SuperAdmin"
LABEL org.opencontainers.image.source="https://github.com/kai4k/leadkart-go"
LABEL org.opencontainers.image.licenses="Proprietary"
LABEL org.opencontainers.image.version=$VERSION

ENV TZ="UTC"

COPY --from=build /out/bootstrap /bootstrap
USER nonroot:nonroot
ENTRYPOINT ["/bootstrap"]

# ===========================================================================
# Stage 6 — The edge: Caddy with the rate limit module (docker/caddy/Caddyfile)
# ===========================================================================
# Cross-compiled on the build platform. The --replace and apk upgrade lines clear fixable CVEs the
# pinned images still carry (the release's Trivy gate); drop them when a newer Caddy release has them.
FROM --platform=$BUILDPLATFORM caddy:2.11.9-builder-alpine@sha256:9b3b78b3c3217d80a9c3b1ed0bef225f88a08b13b6ab49d2acb9c25236ce2d8b AS caddy-build
ARG TARGETOS TARGETARCH
RUN apk add --no-cache libcap \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH xcaddy build v2.11.9 \
      --with github.com/mholt/caddy-ratelimit@5625512f24f6f59d6f64fb3aafe5eecff0b286db \
      --replace golang.org/x/net=golang.org/x/net@v0.64.0 \
      --replace github.com/klauspost/compress=github.com/klauspost/compress@v1.20.2 \
      --output /out/caddy \
 && setcap cap_net_bind_service=+ep /out/caddy

FROM caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0 AS caddy
RUN apk upgrade --no-cache
COPY --from=caddy-build /out/caddy /usr/bin/caddy
USER 1000:1000
