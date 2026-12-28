# syntax=docker/dockerfile:1.7
# =============================================================================
# Standalone codex-hub image (Codex 0.180.0 single-client proxy + Vue 3 console).
# Build context: next/ (required for localsdk/runtime-contract replace directives
# and the sibling codex-cli Rust transport helper).
#
#   docker build -f next/plugins/codex/codex-hub/Dockerfile next/ -t codex-hub:latest
# =============================================================================

ARG NODE_IMAGE=node:22-alpine
ARG RUST_IMAGE=rust:1.85-bookworm
ARG GO_IMAGE=golang:1.27-bookworm
ARG RUNTIME_IMAGE=debian:bookworm-slim

# -----------------------------------------------------------------------------
# Stage 1: Build Vue 3 + Element Plus admin console -> internal/webui/dist
# -----------------------------------------------------------------------------
FROM ${NODE_IMAGE} AS web-builder
WORKDIR /src/plugins/codex/codex-hub/web
COPY plugins/codex/codex-hub/web/package.json plugins/codex/codex-hub/web/package-lock.json ./
RUN --mount=type=cache,id=codex-hub-npm,target=/root/.npm \
    npm ci
COPY plugins/codex/codex-hub/web/ ./
RUN npm run build

# -----------------------------------------------------------------------------
# Stage 2: Build official-aligned Rust transport helper sub2api-codex-cli
# -----------------------------------------------------------------------------
FROM ${RUST_IMAGE} AS cli-builder
ARG TARGETARCH=amd64
WORKDIR /src/codex-cli
COPY codex-cli/Cargo.toml codex-cli/Cargo.lock ./
COPY codex-cli/src ./src
RUN --mount=type=cache,id=codex-hub-cargo-reg,sharing=locked,target=/usr/local/cargo/registry \
    --mount=type=cache,id=codex-hub-cargo-git,sharing=locked,target=/usr/local/cargo/git \
    --mount=type=cache,id=codex-hub-cargo-target-${TARGETARCH},sharing=locked,target=/src/codex-cli/target \
    cargo build --release --locked \
 && install -Dm0755 target/release/sub2api-codex-cli /out/sub2api-codex-cli

# -----------------------------------------------------------------------------
# Stage 3: Build standalone Go binary codex-hub with embedded webui/dist
# -----------------------------------------------------------------------------
FROM ${GO_IMAGE} AS go-builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ENV CGO_ENABLED=0 GOWORK=off GOFLAGS=-buildvcs=false
WORKDIR /src
COPY sdk ./sdk
COPY runtime-contract ./runtime-contract
COPY plugins/codex/codex-hub ./plugins/codex/codex-hub
COPY --from=web-builder /src/plugins/codex/codex-hub/internal/webui/dist ./plugins/codex/codex-hub/internal/webui/dist
WORKDIR /src/plugins/codex/codex-hub
RUN --mount=type=cache,id=codex-hub-gomod,target=/go/pkg/mod \
    --mount=type=cache,id=codex-hub-gobuild,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/codex-hub ./cmd/codex-hub

# -----------------------------------------------------------------------------
# Stage 4: Minimal non-root runtime image
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="codex-hub"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 codexhub \
 && useradd -u 10001 -g codexhub -d /app -s /usr/sbin/nologin codexhub \
 && mkdir -p /app/bin \
 && chown -R codexhub:codexhub /app

COPY --from=go-builder --chmod=0755 /out/codex-hub /app/codex-hub
COPY --from=cli-builder --chmod=0755 /out/sub2api-codex-cli /app/bin/sub2api-codex-cli

ENV CODEX_HUB_LISTEN=:18900 \
    CODEX_HUB_CLI_BIN=/app/bin/sub2api-codex-cli \
    PATH=/app/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

USER codexhub
WORKDIR /app
EXPOSE 18900

HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/18900 && printf 'GET /healthz HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && head -n1 <&3 | grep -q ' 200 '"]

ENTRYPOINT ["/app/codex-hub"]
