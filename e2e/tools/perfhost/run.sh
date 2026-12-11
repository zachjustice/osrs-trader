#!/bin/bash
# Runs the load harness against flip at REVISION inside a container shaped
# like the production droplet (e2e/README.md, "In a container shaped like the
# host").
#
#   e2e/tools/perfhost/run.sh REVISION [load flags...]
#
# REVISION is any git revision, or "." for this checkout with its uncommitted
# changes. The harness, this directory and the pprof hook always come from
# this checkout, so every revision compared sees the same load. Results go to
# $FLIP_PERF_OUT/NAME (default ~/flip-perf/NAME): report.md, load.log,
# cpu.pprof (flip web over the soak), samples.txt, sar.txt, server.log and
# build.txt.
#
# Environment:
#   NAME          result directory (default: the revision's short hash and the time)
#   MARKET_DB     market.db to seed from (default: the main checkout's data/market.db)
#   WIKI          production-scale Wiki corpus (default: the main checkout's data/perf-wiki)
#   HOST_CPU_MAX  flip's CPU limit once the load starts (default "1700 10000"; see calibrate.sh)
#   CHECK_SPEED   0 skips the speed check below
set -euo pipefail
rev=${1:?usage: run.sh REVISION [load flags...]}
shift
here=$(cd "$(dirname "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
main=$(dirname "$(git -C "$here" rev-parse --path-format=absolute --git-common-dir)")
market=${MARKET_DB:-$main/data/market.db}
wiki=${WIKI:-$main/data/perf-wiki}
outroot=${FLIP_PERF_OUT:-$HOME/flip-perf}
[[ -f $market ]] || { echo "run.sh: no market.db at $market; set MARKET_DB" >&2; exit 2; }
[[ -f $wiki/meta.json ]] || { echo "run.sh: no Wiki corpus at $wiki; set WIKI, or build one (e2e/README.md)" >&2; exit 2; }

# A busy Mac, such as one running a CI job on the self-hosted runner, runs
# the vCPU slower than calibrated, and the run would measure that instead of
# flip. Refuse when production's speed needs a limit 25 % off this one.
limit=${HOST_CPU_MAX:-1700 10000}
if [[ ${CHECK_SPEED:-1} != 0 ]]; then
  echo "checking this machine's speed"
  speed=$(HOST_CPU_MAX=$limit "$here/calibrate.sh" 2>&1 | tail -3)
  need=$(sed -n 's/.*HOST_CPU_MAX="\([0-9]*\) 10000"/\1/p' <<< "$speed")
  read -r quota period <<< "$limit"
  have=$((quota * 10000 / period))
  if [[ -z $need ]] || ((need * 4 > have * 5 || need * 5 < have * 4)); then
    echo "$speed" >&2
    echo "run.sh: production's speed now needs HOST_CPU_MAX=\"$need 10000\", not \"$have 10000\"; is something else running? (CHECK_SPEED=0 skips this check)" >&2
    exit 3
  fi
fi

if [[ $rev == . ]]; then
  sha="$(git -C "$root" rev-parse --short HEAD)-dirty"
else
  sha=$(git -C "$root" rev-parse --short "$rev^{commit}")
fi
name=${NAME:-$sha-$(date +%Y%m%d-%H%M%S)}
out=$outroot/$name
build=$outroot/.build/$name
image=flip-perfhost:$name
mkdir -p "$out"
rm -rf "$build"
mkdir -p "$build/src"
trap 'rm -rf "$build"; docker rmi -f "$image" >/dev/null 2>&1 || true' EXIT

# checkout copies this checkout's files under the given paths, uncommitted
# changes included, into the build tree.
checkout() {
  (cd "$root" && git ls-files -co --exclude-standard -z -- "$@" |
    while IFS= read -r -d '' f; do [[ -e $f ]] && printf '%s\0' "$f"; done |
    tar --null -T - -cf -) | tar -x -C "$build/src"
}
# The tree: REVISION's, with this checkout's harness, perf host and pprof hook.
if [[ $rev == . ]]; then
  checkout .
else
  git -C "$root" archive "$rev" | tar -x -C "$build/src"
fi
rm -rf "$build/src/e2e"
checkout e2e cmd/flip/pprof.go
{
  echo "flip: $rev ($sha)"
  echo "harness: $(git -C "$root" rev-parse --short HEAD)$(git -C "$root" diff --quiet HEAD -- e2e || echo ' with uncommitted e2e changes')"
  echo "HOST_CPU_MAX: $limit"
  echo "${speed:-speed not checked}"
  echo "load flags: $*"
} > "$out/build.txt"

# SQLite can't open -market-db from a read-only mount, so the container gets
# a copy, refreshed when the source moves.
data=$outroot/.data
mkdir -p "$data"
if [[ ! -f $data/market.db || $market -nt $data/market.db ]]; then
  echo "copying $market"
  sqlite3 -readonly "$market" ".backup '$data/market.db.tmp'"
  mv "$data/market.db.tmp" "$data/market.db"
fi

echo "building $sha for Linux"
arch=$(docker version -f '{{.Server.Arch}}')
cd "$build/src"
GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -tags pprof -o bin/flip ./cmd/flip
(cd e2e && GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -o ../linuxbin/load ./tools/load)
(cd web && npm ci --silent && npm run build --silent > /dev/null && rm -rf node_modules)
# tools/qa resolves <bin>/../web/dist, so the wrapper sits beside bin/. It
# puts each flip process in its cgroup, with the units' GOMEMLIMIT.
mkdir -p onecpu
cat > onecpu/flip <<'EOF'
#!/bin/sh
case "$1" in web) g=web ;; scorer) g=scorer ;; *) g=other ;; esac
echo $$ > /sys/fs/cgroup/host/$g/cgroup.procs
case "$1" in
  web) exec env GOMAXPROCS=1 GOMEMLIMIT=430MiB FLIP_PPROF_ADDR=127.0.0.1:6060 /src/bin/flip "$@" ;;
  scorer) exec env GOMAXPROCS=1 GOMEMLIMIT=320MiB /src/bin/flip "$@" ;;
  *) exec env GOMAXPROCS=1 /src/bin/flip "$@" ;;
esac
EOF
chmod +x onecpu/flip
cp "$here/Dockerfile" "$build/"
gover=$(go env GOVERSION)
docker build -q --build-arg GO_VERSION="${gover#go}" -t "$image" "$build" > /dev/null

echo "running; results in $out (about 45 minutes)"
status=0
docker run --rm --name "perfhost-$name" --privileged --cgroupns=private \
  --memory=5g --memory-swap=9g -e HOST_CPU_MAX="$limit" \
  -v "$data:/data/market" -v "$wiki:/data/wiki:ro" -v "$out:/out" \
  "$image" /src/e2e/tools/perfhost/cg.sh /src/e2e/tools/perfhost/inside.sh "$@" || status=$?
echo "load exited $status; report: $out/report.md"
exit $status
