# SpliceCache container image.
#
# Build (BuildKit is required; it is the default builder since Docker 23):
#
#   docker build \
#     --build-arg VERSION="$(cat VERSION)" \
#     --build-arg COMMIT="$(git rev-parse --short HEAD)" \
#     --build-arg BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
#     -t splicecache:"$(cat VERSION)" .
#
# The build stage runs on the build machine and cross-compiles for the target
# platform, so "docker buildx build --platform linux/amd64,linux/arm64" needs
# no emulation. The project has no third-party modules: GOPROXY=off makes the
# build fail instead of downloading anything.

ARG GO_VERSION=1.27

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.0.0-dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown

ENV CGO_ENABLED=0 \
    GOPROXY=off \
    GOTOOLCHAIN=local

WORKDIR /src
COPY . .

RUN GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    go build -trimpath -buildvcs=false \
      -ldflags "-s -w \
        -X github.com/snclabs/splice-cache/internal/version.Release=${VERSION} \
        -X github.com/snclabs/splice-cache/internal/version.Commit=${COMMIT} \
        -X github.com/snclabs/splice-cache/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/usr/local/bin/ \
      ./cmd/splicecache-server ./cmd/splicecache-cli

# Root file system of the final image: the two binaries, CA certificates for
# outbound TLS, the account the server runs as, a home directory it may write
# to (demo mode stores the local CLI credential there) and /tmp.
RUN mkdir -p /out/etc/ssl/certs /out/var/lib/splicecache /out/tmp \
 && cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ca-certificates.crt \
 && echo 'splicecache:x:10001:10001:SpliceCache:/var/lib/splicecache:/sbin/nologin' > /out/etc/passwd \
 && echo 'splicecache:x:10001:' > /out/etc/group \
 && chown 10001:10001 /out/var/lib/splicecache \
 && chmod 0700 /out/var/lib/splicecache \
 && chmod 1777 /out/tmp

FROM scratch

ARG VERSION=0.0.0-dev
ARG COMMIT=unknown

LABEL org.opencontainers.image.title="SpliceCache" \
      org.opencontainers.image.description="Standalone cache server that decomposes queries, reuses partial results and recomputes only what changed." \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.source="https://github.com/snclabs/splice-cache" \
      org.opencontainers.image.licenses="Apache-2.0"

COPY --from=build /out/ /

ENV HOME=/var/lib/splicecache

# Only HOME is tied to this uid. Under another uid (for example one assigned
# by an orchestrator) HOME is not writable, and a demo server then logs a
# warning that it could not store the credential for the local CLI.
USER 10001:10001

# 7410 API, 7411 RESP2 listener (off unless enabled), 7412 diagnostics.
EXPOSE 7410 7411 7412

# "splicecache-cli health" exits 0 when the server is ready. It asks the
# diagnostics listener on 127.0.0.1:7412; set SPLICECACHE_ADMIN_ADDR when the
# diagnostics port is changed.
HEALTHCHECK --interval=15s --timeout=5s --start-period=30s --retries=3 \
  CMD ["splicecache-cli", "health"]

# SIGTERM (docker stop) starts a graceful shutdown; the default grace period
# is 30 seconds, so stop with a timeout above that: docker stop -t 45.
STOPSIGNAL SIGTERM

ENTRYPOINT ["splicecache-server"]
# Demo mode needs no configuration. For production, mount a configuration and
# its secret files and pass: --config /etc/splicecache/splicecache.yaml
CMD ["--mode", "demo", "--bind", "0.0.0.0"]
