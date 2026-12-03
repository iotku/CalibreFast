# syntax=docker/dockerfile:1
#
# CalibreFast in a container: docs/DOCKER.md. Build and run with compose:
#
#     cp calibrefast.env.example calibrefast.env   # then edit it
#     docker compose up -d --build
#
# The browser code is already built (static/dist/ is committed), so this
# only compiles the Go server. SQLite is C (cgo), hence a Debian build
# image with gcc and a Debian runtime with the same C library.

ARG GO_VERSION=1.26

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY server ./server
COPY pkg ./pkg
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go build -tags sqlite_fts5 -trimpath -ldflags="-s -w" \
    -o /out/CalibreFast ./server

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*

# The server reads templates/ and static/ from its working directory, and
# writes the catalog's page files into pages/ there (made again at every
# start: nothing to keep). pages/ is writable by any user, for compose's
# PUID/PGID.
WORKDIR /app
COPY --from=build /out/CalibreFast /app/CalibreFast
COPY templates /app/templates
COPY static /app/static
RUN groupadd --gid 1000 calibrefast \
    && useradd --uid 1000 --gid 1000 --no-create-home --home-dir /data calibrefast \
    && mkdir -p /app/pages /data /cache /library \
    && chmod 1777 /app/pages \
    && chown calibrefast:calibrefast /data /cache
USER calibrefast

# Every option can be a CF_ variable (calibrefast.env.example); these are
# the container's defaults, and the folders to mount.
ENV CF_BASEDIR=/library \
    CF_DATADIR=/data \
    CF_CACHEDIR=/cache \
    CF_PORT=8080
VOLUME ["/data", "/cache"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=6s --start-period=2m --retries=3 \
    CMD ["/app/CalibreFast", "-healthcheck"]

# -supervise keeps the port open and starts the server again whenever it
# stops (the Server page's Stop button), so connections wait instead of
# failing. One-off tasks replace it: docker compose run --rm calibrefast
# -create-user NAME -admin
ENTRYPOINT ["/app/CalibreFast"]
CMD ["-supervise"]
