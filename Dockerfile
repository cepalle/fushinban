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
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/nezuban ./cmd/nezuban

FROM alpine:3.25 AS runtime
# The base image can be older than the security fixes of its packages.
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -u 1000 -s /sbin/nologin nezuban && \
    install -d -o nezuban -g nezuban /app/state && \
    ln -s nezuban /app/shinken # the former name of the program
WORKDIR /app
COPY --from=builder /out/nezuban /app/nezuban
COPY --chown=nezuban:nezuban configs /app/configs
USER nezuban
EXPOSE 8090 6557 5667 7768 7769 7770 7771 7772 7773
ENTRYPOINT ["/app/nezuban"]
CMD ["all-in-one", "--config-dir", "/app/configs/demo", "--api-addr", ":8090"]
