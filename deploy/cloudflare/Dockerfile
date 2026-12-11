# The hosted relay as a Cloudflare Container: the same Go relay as GKE and
# self-host, with its SQLite file streamed to R2 by Litestream, because a
# container's disk is wiped on every restart. Built from the repo root.

# Compiled natively and cross-built for the target: Cloudflare runs amd64,
# and the Go compiler run under amd64 emulation (an arm64 Mac) can crash.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS go-builder
ARG TARGETOS=linux TARGETARCH=amd64
WORKDIR /src/daemon-go
COPY daemon-go/go.mod daemon-go/go.sum ./
RUN go mod download
COPY daemon-go/ ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /repowire .

FROM litestream/litestream:0.5.20-scratch AS litestream

FROM debian:bookworm-slim
# sqlite3 is for drills and backups (.backup), never used by the relay.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates sqlite3 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --home-dir /app repowire \
    && mkdir -p /data && chown repowire /data && chmod 700 /data
COPY --from=go-builder /repowire /usr/local/bin/repowire
COPY --from=litestream /usr/local/bin/litestream /usr/local/bin/litestream
COPY deploy/cloudflare/litestream.yml /etc/litestream.yml
COPY deploy/cloudflare/entrypoint.sh /usr/local/bin/relay-entrypoint
USER repowire
WORKDIR /app
ENV REPOWIRE_RELAY_STATE_DB=/data/relay.db \
    REPOWIRE_RELAY_OAUTH_DB=/data/relay.db
EXPOSE 8000
ENTRYPOINT ["relay-entrypoint"]
