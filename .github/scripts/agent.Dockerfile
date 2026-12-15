# Only the trusted driver supplies manifests. Never run ticket code online.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff
COPY . /opt/deps/
RUN set -eu; cd /opt/deps; \
  case "$(uname -m)" in \
    aarch64) arch=arm64; digest=c43161714546e5d65752727747aa2cec49248b03429bc26d406a8c1b097cee85 ;; \
    x86_64) arch=x64; digest=041b90ba23e6cdf953295aa9eb437e4eba1e161eb492d52b63c1860ae428a463 ;; \
    *) exit 1 ;; \
  esac; \
  curl -fsS "https://nodejs.org/dist/v22.24.0/node-v22.24.0-linux-${arch}.tar.gz" -o node.tar.gz; \
  echo "$digest  node.tar.gz" | sha256sum -c -; \
  tar -C /usr/local --strip-components=1 -xf node.tar.gz; rm node.tar.gz; \
  export GOPATH=/opt/go GOPROXY=https://proxy.golang.org GOTOOLCHAIN=local; \
  go mod download; (cd e2e && go mod download); \
  cd web; npm ci --ignore-scripts --no-audit --no-fund --cache /opt/npm; rm -rf node_modules

# Seed common test dependencies using only this toolchain's standard library.
# The image is read-only. Copy once on the first Go call in each fresh worker.
RUN set -eu; \
  GOTOOLCHAIN=local GOPROXY=off GOCACHE=/opt/go-build \
    go build testing testing/internal/testdeps encoding/json crypto/sha256 net/http; \
  mkdir -p /opt/agent/bin; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    'cache=/tmp/home/.cache/go-build' \
    'if [ "${HOME:-}" = /tmp/home ] && [ -z "${GOCACHE:-}" ] && [ ! -d "$cache" ]; then' \
    '  dir=$(mktemp -d)' \
    '  mkdir -p /tmp/home/.cache' \
    '  cp -R /opt/go-build "$dir/seed"' \
    '  mv -Tn "$dir/seed" "$cache"' \
    '  rm -rf "$dir"' \
    'fi' \
    'exec /usr/local/go/bin/go "$@"' > /opt/agent/bin/go; \
  chmod 755 /opt/agent/bin/go
