# Only the trusted driver supplies manifests. Never run ticket code online.
FROM eclipse-temurin:11-jdk-jammy@sha256:729bc043eee2726a4e7fb2e14e31eabc153d8fee0b6072bedcedc4a260216159 AS jdk
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff
# Account administration records the operator via os/user.Current in e2e.
RUN groupadd -g 10001 worker && useradd -u 10001 -g 10001 -M -d /tmp/home -s /usr/sbin/nologin worker
COPY go.mod go.sum /opt/deps/
COPY e2e/ /opt/deps/e2e/
COPY web/ /opt/deps/web/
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

# Build only from trusted manifests, with all lifecycle scripts disabled.
# Install-script requirements in the pinned lock invalidate the snapshot.
RUN set -eu; cd /opt/deps/web; \
  npm ci --offline --ignore-scripts --no-audit --no-fund --cache /opt/npm; \
  if node -e 'const root = require("./package.json"); const deps = require("./node_modules/.package-lock.json").packages; process.exitCode = ["preinstall","install","postinstall","prepublish","preprepare","prepare","postprepare"].some(k => root.scripts?.[k]) || Object.values(deps).some(p => p.hasInstallScript) ? 1 : 0'; then \
    tar -cf /opt/web.tar node_modules; \
  fi; rm -rf node_modules; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    'if [ "${HOME:-}" = /tmp/home ] && [ ! -e "$HOME/.npm-seeded" ]; then' \
    '  flock "$HOME/.npm-seed.lock" sh -ec '"'"'if [ ! -e "$HOME/.npm-seeded" ]; then mkdir -p "$HOME/.npm"; cp -Rn /opt/npm/. "$HOME/.npm/"; touch "$HOME/.npm-seeded"; fi'"'" \
    'fi' > /opt/agent/bin/agent-npm-cache; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    'case "${1:-}" in' \
    '  run|run-script|test|t|start|stop|restart|--version|-v) ;;' \
    '  *) /opt/agent/bin/agent-npm-cache ;;' \
    'esac' \
    'exec /usr/local/bin/npm "$@"' > /opt/agent/bin/npm; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    '/opt/agent/bin/agent-npm-cache' \
    'exec /usr/local/bin/npx "$@"' > /opt/agent/bin/npx; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    'if [ "$#" -ne 0 ]; then echo "Use agent-web-install without arguments, or npm ci --offline for custom options." >&2; exit 2; fi' \
    'for parent in /tmp/work /tmp /; do' \
    '  for file in package.json package-lock.json npm-shrinkwrap.json .npmrc; do' \
    '    if [ -e "$parent/$file" ]; then exec npm ci --offline; fi' \
    '  done' \
    'done' \
    'if [ "$PWD" != /tmp/work/web ] || [ ! -f /opt/web.tar ] ||' \
    '    [ -e .npmrc ] || [ -e npm-shrinkwrap.json ] ||' \
    '    [ -e "$HOME/.npmrc" ] || [ -e /usr/local/etc/npmrc ] ||' \
    '    [ "${NODE_ENV+x}" ] || [ "${NODE_OPTIONS+x}" ] ||' \
    '    env | grep -i "^npm_config_" | grep -vE "^(npm_config_offline=true|npm_config_cache=/tmp/home/\.npm)$" >/dev/null ||' \
    '    ! cmp -s package.json /opt/deps/web/package.json ||' \
    '    ! cmp -s package-lock.json /opt/deps/web/package-lock.json; then' \
    '  exec npm ci --offline' \
    'fi' \
    'rm -rf node_modules' \
    'exec tar -xf /opt/web.tar' > /opt/agent/bin/agent-web-install; \
  chmod 755 /opt/agent/bin/npm /opt/agent/bin/npx /opt/agent/bin/agent-npm-cache /opt/agent/bin/agent-web-install

COPY --from=jdk /opt/java/openjdk /opt/jdk
RUN apt-get update && apt-get install -y --no-install-recommends fontconfig fonts-dejavu-core && \
  rm -rf /var/lib/apt/lists/* && ln -s /opt/jdk/bin/javac /usr/local/bin/javac
COPY runelite-plugin/ /opt/deps/runelite-plugin/
RUN set -eu; cd /opt/deps/runelite-plugin; \
  JAVA_HOME=/opt/jdk GRADLE_USER_HOME=/opt/gradle ./gradlew --no-daemon prepareOffline; \
  rm -rf /opt/gradle/daemon /opt/gradle/native /opt/gradle/caches/8.*; \
  printf '%s\n' '#!/bin/sh' \
    'set -eu' \
    'if [ "${HOME:-}" = /tmp/home ] && [ -z "${GRADLE_USER_HOME:-}" ]; then' \
    '  export GRADLE_USER_HOME="$HOME/.gradle"' \
    '  if [ ! -e "$HOME/.gradle-seeded" ]; then' \
    '    flock "$HOME/.gradle-seed.lock" sh -ec '\''if [ ! -e "$HOME/.gradle-seeded" ]; then mkdir -p "$GRADLE_USER_HOME/caches"; cp -Rn /opt/gradle/wrapper "$GRADLE_USER_HOME/"; cp -Rn /opt/gradle/caches/modules-2 "$GRADLE_USER_HOME/caches/"; touch "$HOME/.gradle-seeded"; fi'\''' \
    '  fi' \
    'fi' \
    'exec /opt/jdk/bin/java "$@"' > /usr/local/bin/java; \
  chmod 755 /usr/local/bin/java
