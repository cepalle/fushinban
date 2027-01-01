# SPDX-License-Identifier: AGPL-3.0-or-later

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/fushinban ./cmd/fushinban

FROM alpine:3.25 AS runtime
# The base image can be older than the security fixes of its packages.
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -u 1000 -s /sbin/nologin fushinban && \
    install -d -o fushinban -g fushinban /app/state
WORKDIR /app
COPY --from=builder /out/fushinban /app/fushinban
COPY --chown=fushinban:fushinban configs /app/configs
USER fushinban
EXPOSE 8090 6557 5667 7768 7769 7770 7771 7772 7773
HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8090/healthz >/dev/null || exit 1
ENTRYPOINT ["/app/fushinban"]
CMD ["all-in-one", "--config-dir", "/app/configs/demo", "--api-addr", ":8090"]
