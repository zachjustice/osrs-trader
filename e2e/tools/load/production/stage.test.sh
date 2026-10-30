#!/usr/bin/env bash
# Behavioural tests for stage.sh. An ssh stub on PATH runs each remote command
# locally against a throwaway directory and records the host it was given, so
# the tests see the staged files and their modes as the host would.
#
# Run: bash e2e/tools/load/production/stage.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STAGE="$SCRIPT_DIR/stage.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin"
cat > "$WORK/bin/ssh" <<'STUB'
#!/usr/bin/env bash
# The host is the first argument; the remote command is the last.
printf '%s\n' "$1" >> "$SSH_HOSTS"
exec bash -c "${@: -1}"
STUB
chmod +x "$WORK/bin/ssh"
export PATH="$WORK/bin:$PATH"

printf 'binary' > "$WORK/load"
printf 'FLIP_LOAD_ADMIN_EMAIL=a@example.com\n' > "$WORK/admin.env"

failures=0
fail() { echo "FAIL: $*"; failures=$((failures + 1)); }
mode() { stat -f %Lp "$1" 2>/dev/null || stat -c %a "$1"; }

# stage runs stage.sh against a fresh host directory; extra env goes first.
stage() {
  rm -rf "$WORK/host" && mkdir "$WORK/host"
  : > "$WORK/hosts"
  env SSH_HOSTS="$WORK/hosts" FLIP_LOAD_ADMIN_ENV="$WORK/admin.env" \
    FLIP_LOAD_REMOTE_DIR="$WORK/host/flip-load" "$@" bash "$STAGE" "$WORK/load" >"$WORK/out" 2>&1
}

# Every file lands with the content it was given; the directory and the
# credentials are private, and the scripts are executable.
stage
[[ $? -eq 0 ]] || fail "staging exited non-zero: $(cat "$WORK/out")"
d="$WORK/host/flip-load"
cmp -s "$WORK/load" "$d/load" || fail "load binary differs"
cmp -s "$WORK/admin.env" "$d/admin.env" || fail "admin.env differs"
cmp -s "$SCRIPT_DIR/../../../testdata/wiki/meta.json" "$d/e2e/testdata/wiki/meta.json" || fail "meta.json differs"
for f in run.sh sample.sh shim/ssh; do
  cmp -s "$SCRIPT_DIR/$f" "$d/$f" || fail "$f differs"
done
[[ $(mode "$d") == 700 ]] || fail "directory mode $(mode "$d"), want 700"
[[ $(mode "$d/admin.env") == 600 ]] || fail "admin.env mode $(mode "$d/admin.env"), want 600"
for f in load run.sh sample.sh shim/ssh; do
  [[ $(mode "$d/$f") == 700 ]] || fail "$f mode $(mode "$d/$f"), want 700"
done
[[ $(sort -u "$WORK/hosts") == flipprod ]] || fail "hosts used: $(sort -u "$WORK/hosts" | tr '\n' ' '), want flipprod"

# FLIP_LOAD_SSH_HOST replaces the alias for every call.
stage FLIP_LOAD_SSH_HOST=otherhost
[[ $(sort -u "$WORK/hosts") == otherhost ]] || fail "override hosts used: $(sort -u "$WORK/hosts" | tr '\n' ' ')"

# A directory left from an earlier run is not touched: staging stops before
# writing credentials into it.
rm -rf "$WORK/host" && mkdir -p "$WORK/host/flip-load"
: > "$WORK/hosts"
SSH_HOSTS="$WORK/hosts" FLIP_LOAD_ADMIN_ENV="$WORK/admin.env" FLIP_LOAD_REMOTE_DIR="$WORK/host/flip-load" \
  bash "$STAGE" "$WORK/load" >"$WORK/out" 2>&1
[[ $? -ne 0 ]] || fail "staging over an existing directory succeeded"
[[ ! -e "$WORK/host/flip-load/admin.env" ]] || fail "admin.env written into an existing directory"
grep -q "already exists" "$WORK/out" || fail "no explanation for the existing directory: $(cat "$WORK/out")"

# Missing credentials fail before the host is contacted.
stage FLIP_LOAD_ADMIN_ENV="$WORK/missing.env"
[[ $? -ne 0 ]] || fail "staging without credentials succeeded"
[[ ! -s "$WORK/hosts" ]] || fail "host contacted without credentials"

if [[ $failures -gt 0 ]]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "ok"
