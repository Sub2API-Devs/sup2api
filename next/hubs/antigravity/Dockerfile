# syntax=docker/dockerfile:1.7
# =============================================================================
# Standalone antigravity-hub image (Antigravity dual-channel runtime + Vue 3 console).
# Build context: next/ (sdk, runtime-contract, and the shared Hub core subhub are
# siblings of this module).
#
#   docker build -f next/hubs/antigravity/Dockerfile next/ -t antigravity-hub:latest
#
# Export the standalone single binary for host deployments with:
#
#   docker build -f next/hubs/antigravity/Dockerfile next/ \
#     --target antigravity-hub-bin --output type=local,dest=out
# =============================================================================

ARG NODE_IMAGE=node:24-alpine
ARG GO_IMAGE=golang:1.27.5-bookworm
ARG RUNTIME_IMAGE=debian:bookworm-slim

# -----------------------------------------------------------------------------
# Stage 1: Build Vue 3 + Element Plus admin console -> internal/webui/dist
# -----------------------------------------------------------------------------
FROM ${NODE_IMAGE} AS web-builder
WORKDIR /src/hubs/antigravity/web
COPY hubs/antigravity/web/package.json hubs/antigravity/web/package-lock.json ./
RUN --mount=type=cache,id=antigravity-hub-npm,target=/root/.npm \
    npm ci
# Shared console sources, imported through the Vite alias @subhub/web-kit.
COPY subhub/web-kit /src/subhub/web-kit
COPY hubs/antigravity/web/ ./
RUN npm run build

# -----------------------------------------------------------------------------
# Stage 2: Build the single Go binary antigravity-hub, which embeds webui/dist
# -----------------------------------------------------------------------------
FROM ${GO_IMAGE} AS go-builder
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOWORK=off GOFLAGS=-buildvcs=false
WORKDIR /src
COPY sdk ./sdk
COPY runtime-contract ./runtime-contract
COPY subhub ./subhub
COPY hubs/antigravity ./hubs/antigravity
COPY --from=web-builder /src/hubs/antigravity/internal/webui/dist ./hubs/antigravity/internal/webui/dist
WORKDIR /src/hubs/antigravity
RUN --mount=type=cache,id=antigravity-hub-gomod,target=/go/pkg/mod \
    --mount=type=cache,id=antigravity-hub-gobuild,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/antigravity-hub ./cmd/antigravity-hub

# -----------------------------------------------------------------------------
# Stage 3: Binary export for host deployments (--target antigravity-hub-bin)
# -----------------------------------------------------------------------------
FROM scratch AS antigravity-hub-bin
COPY --from=go-builder /out/antigravity-hub /antigravity-hub

# -----------------------------------------------------------------------------
# Stage 4: Minimal non-root runtime image
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="antigravity-hub"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 antigravityhub \
 && useradd -u 10001 -g antigravityhub -d /app -s /usr/sbin/nologin antigravityhub \
 && install -d -o antigravityhub -g antigravityhub /app \
 && install -d -m 0700 -o antigravityhub -g antigravityhub /app/state

COPY --from=go-builder --chmod=0755 /out/antigravity-hub /app/antigravity-hub

ENV ANTIGRAVITY_HUB_LISTEN=:18920 \
    ANTIGRAVITY_HUB_STATE_DIR=/app/state

USER antigravityhub
WORKDIR /app
EXPOSE 18920

HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/18920 && printf 'GET /healthz HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && head -n1 <&3 | grep -q ' 200 '"]

ENTRYPOINT ["/app/antigravity-hub"]
