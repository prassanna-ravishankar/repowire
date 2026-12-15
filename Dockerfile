# The hosted dashboard is not in this image: repowire-web serves it on the
# relay's host (#768), so a web change never restarts the relay.

# Stage 1: Build the native relay.
FROM golang:1.26-bookworm AS go-builder
WORKDIR /src/daemon-go
COPY daemon-go/go.mod daemon-go/go.sum ./
RUN go mod download
COPY daemon-go/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /repowire .

# Stage 2: Minimal runtime; no Python or Node.js.
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --home-dir /app repowire
WORKDIR /app
COPY --from=go-builder /repowire /usr/local/bin/repowire
USER repowire
EXPOSE 8000
ENTRYPOINT ["repowire"]
CMD ["advanced", "relay", "start", "--host", "0.0.0.0", "--port", "8000"]
