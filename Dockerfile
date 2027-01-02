FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN mkdir -p /out/web/static \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/donkeyx/dead-drop/internal/version.Version=${VERSION}" -o /out/dead-drop ./cmd/dead-drop \
 && GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o /out/web/static/dead-drop.wasm ./cmd/dead-drop-wasm \
 && cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" /out/web/static/wasm_exec.js

# Static runtime: CA certs only. BusyBox is unused; the process is the Go binary.
FROM gcr.io/distroless/static-debian13:latest@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a
WORKDIR /app
COPY --from=builder /out/dead-drop /usr/local/bin/dead-drop
COPY --from=builder /out/web/static /app/web/static
COPY web/static/deaddrop.js web/static/ui.js web/static/htmx.min.js web/static/hx-pending.js web/static/skin.css web/static/mark.jpg web/static/favicon.ico web/static/favicon.png web/static/apple-touch-icon.png web/static/og.png /app/web/static/
USER 10001
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/dead-drop"]
CMD ["serve", "-addr", ":8080", "-static", "/app/web/static"]
