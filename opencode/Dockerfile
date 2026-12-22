# syntax=docker/dockerfile:1
ARG BUILD_FROM=ghcr.io/home-assistant/base:3.24
ARG GO_VERSION=1.25

FROM golang:${GO_VERSION}-alpine AS builder
WORKDIR /src

COPY go.mod ./
COPY main.go ./
COPY internal ./internal
COPY web ./web

# BuildKit supplies TARGETARCH for multi-platform builds. Without it (plain
# docker build), fall back to the native Go architecture.
ARG TARGETARCH
RUN set -eu; \
    arch="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" go build -trimpath -ldflags="-s -w" -o /out/opencode-ha .

FROM ${BUILD_FROM}

COPY --from=builder /out/opencode-ha /usr/local/bin/opencode-ha
COPY rootfs /
RUN chmod 0755 /usr/local/bin/opencode-ha /etc/services.d/opencode-ha/run

LABEL \
    org.opencontainers.image.title="Home Assistant Add-on: OpenCode" \
    org.opencontainers.image.description="Pairs with any OpenCode V2 server and serves its web interface through Home Assistant ingress." \
    org.opencontainers.image.version="1.0.0" \
    org.opencontainers.image.licenses="MIT"
