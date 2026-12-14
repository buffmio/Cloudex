# Stage 1: Build React 19 SPA bundle
FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web/ ./
RUN npm run build

# Stage 2: Build static Go binary with embedded migrations and frontend dist
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS backend
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY migrations/ ./migrations/
COPY web/embed.go ./web/embed.go
COPY --from=frontend /web/dist ./web/dist

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/cloudex ./cmd/cloudex

# Stage 3: Minimal non-root runtime image
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 cloudex \
    && adduser -S -D -H -u 10001 -G cloudex cloudex

COPY --from=backend /out/cloudex /usr/local/bin/cloudex

USER cloudex:cloudex
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/cloudex"]
