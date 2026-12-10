# syntax=docker/dockerfile:1
#
# Three stages: dashboard -> binary -> runtime image.
#
# The runtime image is empty apart from the binary and CA certificates: time
# zones are compiled in, SQLite is pure Go, and the binary is its own health
# check. Nothing to patch, nothing to exec into.
#
# Both build stages run on the builder's own architecture and cross-compile,
# so a multi-arch build needs no emulation:
#   docker buildx build --platform linux/amd64,linux/arm64 -t quotapulse .
#
# Behind a slow link to the default registries:
#   docker build --build-arg GOPROXY=https://goproxy.cn,direct \
#                --build-arg NPM_REGISTRY=https://registry.npmmirror.com .

# Pinned by patch version and digest: a floating 1.27-alpine here once meant
# building on a Go with a known standard-library vulnerability. Dependabot's
# docker updates move the digests.
ARG GO_IMAGE=golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280
ARG NODE_IMAGE=node:22-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498

# ---------- dashboard ----------
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS web
ARG NPM_REGISTRY=https://registry.npmjs.org
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm config set registry "${NPM_REGISTRY}" && npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---------- binary ----------
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG GOPROXY=https://proxy.golang.org,direct
ARG TARGETOS
ARG TARGETARCH
# The release pipeline passes the tag; anything else reports itself as dev.
ARG VERSION=dev
ENV GOPROXY=${GOPROXY} CGO_ENABLED=0
WORKDIR /src

# Dependencies in their own layer: a code change does not download them again.
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY internal/ internal/
# The agent skill, embedded by the root package and served over MCP; the
# dashboard's embed file sits next to the dist the web stage built.
COPY skill.go ./
COPY .agents/skills/quotapulse/ .agents/skills/quotapulse/
COPY web/embed.go web/embed.go
COPY --from=web /web/dist web/dist
RUN GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags="-s -w -X github.com/itswl/quotapulse/internal/buildinfo.Version=${VERSION}" \
      -o /out/quotapulse ./cmd/quotapulse

# scratch has no mkdir: make the data directory here and copy it with its owner.
RUN mkdir -p /out/data

# ---------- runtime ----------
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/quotapulse /quotapulse
COPY --from=build --chown=65532:65532 /out/data /data

ENV QUOTAPULSE_DATA=/data QUOTAPULSE_LISTEN=:8080
# A numeric user: scratch has no /etc/passwd to look a name up in.
USER 65532:65532
VOLUME /data
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=10s --start-period=20s --retries=3 \
    CMD ["/quotapulse", "healthcheck"]

ENTRYPOINT ["/quotapulse"]
