# The perf host's image: Go (the harness builds tools/qa as it starts), the
# tree run.sh assembled, and what cg.sh, sample.sh and inside.sh use. The
# production-shaped limits come from cg.sh.
ARG GO_VERSION
FROM golang:${GO_VERSION}-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends procps util-linux sysstat sqlite3 \
    && rm -rf /var/lib/apt/lists/*
ENV GOTOOLCHAIN=local GOFLAGS=-buildvcs=false TMPDIR=/var/tmp
COPY src /src
RUN cd /src/e2e && go mod download && go build -o /dev/null ./tools/qa
WORKDIR /src/e2e
