#!/usr/bin/env bash
# Exercises the documented Caddy pin-upgrade command with a validation failure.
# The install and restart must remain below the validation command in its
# fail-fast subshell, while its EXIT trap removes validation's scratch state.
# Run: bash deploy/pin-upgrade.test.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/repo/deploy" "$WORK/bin" "$WORK/tmp"

awk '
  /^### Changing the Caddy pin$/ { section = 1; next }
  section && /^   ```sh$/ { printing = 1; next }
  printing && /^   ```$/ { exit }
  printing { sub(/^   /, ""); print }
' "$ROOT/docs/deployment.md" > "$WORK/command.sh"

if [[ ! -s "$WORK/command.sh" ]]; then
  echo "pin-upgrade test: could not find the documented pin-upgrade command" >&2
  exit 1
fi

cat > "$WORK/repo/deploy/validate-caddy.sh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$VALIDATOR"
STUB
chmod +x "$WORK/repo/deploy/validate-caddy.sh"

cat > "$WORK/bin/caddy-new" <<'STUB'
#!/usr/bin/env bash
echo 'validation failed' >&2
exit 1
STUB
chmod +x "$WORK/bin/caddy-new"

cat > "$WORK/bin/install" <<'STUB'
#!/usr/bin/env bash
echo install >> "$CALLS"
exit 1
STUB
chmod +x "$WORK/bin/install"

cat > "$WORK/bin/systemctl" <<'STUB'
#!/usr/bin/env bash
echo "systemctl $*" >> "$CALLS"
exit 1
STUB
chmod +x "$WORK/bin/systemctl"

printf 'old caddy\n' > "$WORK/caddy"
printf 'old backup\n' > "$WORK/caddy.previous"
printf 'FLIP_HOST=flip.example.com\n' > "$WORK/caddy.env"
: > "$WORK/calls"

set +e
(
  cd "$WORK/repo"
  PATH="$WORK/bin:$PATH" TMPDIR="$WORK/tmp" CALLS="$WORK/calls" VALIDATOR="$WORK/bin/caddy-new" \
    CADDY_BIN="$WORK/caddy" CADDYFILE="$WORK/Caddyfile" CADDY_ENV="$WORK/caddy.env" \
    bash "$WORK/command.sh"
) >"$WORK/out" 2>&1
status=$?
set -e

[[ $status -ne 0 ]] || { echo "pin-upgrade test: validation unexpectedly succeeded" >&2; exit 1; }
[[ "$(cat "$WORK/caddy")" == 'old caddy' ]] || { echo "pin-upgrade test: installed Caddy changed" >&2; exit 1; }
[[ "$(cat "$WORK/caddy.previous")" == 'old backup' ]] || { echo "pin-upgrade test: Caddy backup changed" >&2; exit 1; }
[[ ! -s "$WORK/calls" ]] || { echo "pin-upgrade test: install or service restart ran" >&2; exit 1; }
[[ -z "$(find "$WORK/tmp" -mindepth 1 -maxdepth 1 -print -quit)" ]] || {
  echo "pin-upgrade test: validation scratch directory was not removed" >&2
  exit 1
}

echo "pin-upgrade test: ok"
