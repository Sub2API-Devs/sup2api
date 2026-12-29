# syntax=docker/dockerfile:1.7
# =============================================================================
# Standalone codex-hub image (Codex 0.180.0 single-client proxy + Vue 3 console).
# Build context: next/ (required for localsdk/runtime-contract replace directives
# and the sibling codex-cli Rust transport helper).
#
#   docker build -f next/plugins/codex/codex-hub/Dockerfile next/ -t codex-hub:latest
#
# The Rust helper is embedded in codex-hub (build tag embedcli, linux/amd64
# only), so the image and a host deployment both ship one binary. Export it with:
#
#   docker build -f next/plugins/codex/codex-hub/Dockerfile next/ \
#     --target codex-hub-bin --output type=local,dest=out
# =============================================================================

ARG NODE_IMAGE=node:24-alpine
# Same Debian release as RUNTIME_IMAGE: the helper links glibc dynamically and
# must not need a newer one than the runtime has.
ARG RUST_IMAGE=rust:1-bookworm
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
ARG TARGETARCH
WORKDIR /src/codex-cli
COPY codex-cli/Cargo.toml codex-cli/Cargo.lock ./
COPY codex-cli/src ./src
RUN --mount=type=cache,id=codex-hub-cargo-reg,sharing=locked,target=/usr/local/cargo/registry \
    --mount=type=cache,id=codex-hub-cargo-git,sharing=locked,target=/usr/local/cargo/git \
    --mount=type=cache,id=codex-hub-cargo-target-${TARGETARCH},sharing=locked,target=/src/codex-cli/target \
    cargo build --release --locked \
 && install -Dm0755 target/release/sub2api-codex-cli /out/sub2api-codex-cli

# -----------------------------------------------------------------------------
# Stage 3: Build the single Go binary codex-hub, which embeds webui/dist and the
# Rust helper
# -----------------------------------------------------------------------------
FROM ${GO_IMAGE} AS go-builder
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOWORK=off GOFLAGS=-buildvcs=false
WORKDIR /src
COPY sdk ./sdk
COPY runtime-contract ./runtime-contract
COPY plugins/codex/codex-hub ./plugins/codex/codex-hub
COPY --from=web-builder /src/plugins/codex/codex-hub/internal/webui/dist ./plugins/codex/codex-hub/internal/webui/dist
COPY --from=cli-builder /out/sub2api-codex-cli ./plugins/codex/codex-hub/internal/clibin/bin/${TARGETOS}-${TARGETARCH}/sub2api-codex-cli
WORKDIR /src/plugins/codex/codex-hub
RUN --mount=type=cache,id=codex-hub-gomod,target=/go/pkg/mod \
    --mount=type=cache,id=codex-hub-gobuild,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags embedcli -trimpath -ldflags="-s -w" -o /out/codex-hub ./cmd/codex-hub

# -----------------------------------------------------------------------------
# Stage 4: Binary export for host deployments (--target codex-hub-bin)
# -----------------------------------------------------------------------------
FROM scratch AS codex-hub-bin
COPY --from=go-builder /out/codex-hub /codex-hub

# -----------------------------------------------------------------------------
# Stage 5: Minimal non-root runtime image
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="codex-hub"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 codexhub \
 && useradd -u 10001 -g codexhub -d /app -s /usr/sbin/nologin codexhub \
 && install -d -o codexhub -g codexhub /app \
 && install -d -m 0700 -o codexhub -g codexhub /app/state

COPY --from=go-builder --chmod=0755 /out/codex-hub /app/codex-hub

ENV CODEX_HUB_LISTEN=:18900 \
    CODEX_HUB_STATE_DIR=/app/state

USER codexhub
WORKDIR /app
EXPOSE 18900

HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/18900 && printf 'GET /healthz HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && head -n1 <&3 | grep -q ' 200 '"]

ENTRYPOINT ["/app/codex-hub"]
