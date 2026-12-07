# syntax=docker/dockerfile:1.7

ARG NODE_VERSION=24
ARG GO_VERSION=1.26

FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-bookworm-slim AS frontend

WORKDIR /src/web

RUN corepack enable

COPY web/package.json web/pnpm-lock.yaml web/.npmrc ./
RUN --mount=type=cache,id=fofa-panel-pnpm,target=/pnpm/store \
    pnpm install --frozen-lockfile --ignore-scripts --store-dir=/pnpm/store

COPY web/ ./
RUN pnpm typecheck && pnpm build

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY *.go ./
COPY internal/ ./internal/
COPY --from=frontend /src/web/dist ./web/dist

ARG TARGETOS
ARG TARGETARCH

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    go build -buildvcs=false -trimpath -ldflags="-s -w" \
    -o /out/fofa-panel .

# The frontend is embedded in the binary; build tools and source stay in builders.
FROM alpine:3.22

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S app \
    && adduser -S -G app app \
    && mkdir -p /data \
    && chown app:app /data

WORKDIR /app

COPY --from=builder /out/fofa-panel /app/fofa-panel

ENV FOFA_PANEL_ADDR=0.0.0.0:8789
ENV FOFA_PANEL_DATA=/data

EXPOSE 8789
VOLUME ["/data"]

USER app

ENTRYPOINT ["/app/fofa-panel"]
