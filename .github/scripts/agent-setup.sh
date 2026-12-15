#!/usr/bin/env bash
# Print only the immutable image ID. The build context excludes the checkout,
# local credentials, provider settings and all ticket-controlled files.
set -euo pipefail
cd "$(dirname "$0")/../.."
docker info --format '{{.OSType}}' 2>/dev/null | grep -qx linux || {
  echo "Install Docker and start a local Linux engine for isolated ticket workers." >&2
  exit 1
}
if [[ "${AGENT_EXCHANGE:-}" == 1 || -n "${1:-}" ]]; then
  if [[ ! "${AGENT_IMAGE:-}" =~ ^sha256:[0-9a-f]{64}$ ]] ||
      ! docker image inspect "$AGENT_IMAGE" >/dev/null 2>&1; then
    echo "For supervised exchange and optimizer trials pin a local Docker image ID in AGENT_IMAGE." >&2
    exit 1
  fi
  echo "$AGENT_IMAGE"
  exit 0
fi
# Check the same sign-in the clients will use. Ignore unrelated shell keys.
client=(env -i "HOME=$HOME" "PATH=$PATH" "USER=${USER:-}" "LOGNAME=${LOGNAME:-}")
"${client[@]}" claude auth status >/dev/null 2>&1 && claude --help | grep -F -- '--restricted' >/dev/null || {
  echo 'Install Claude Code with --restricted support and run claude auth login.' >&2
  exit 1
}
"${client[@]}" codex login status >/dev/null 2>&1 && codex exec --help 2>/dev/null | grep -F -- '--ignore-user-config' >/dev/null || {
  echo 'Install Codex CLI with --ignore-user-config support and run codex login.' >&2
  exit 1
}
context="$(mktemp -d)"
trap 'rm -rf "$context"' EXIT
mkdir "$context/e2e" "$context/web"
cp .github/scripts/agent.Dockerfile "$context/Dockerfile"
cp go.mod go.sum "$context/"
cp e2e/go.mod e2e/go.sum "$context/e2e/"
cp web/package.json web/package-lock.json "$context/web/"
mkdir -p .scratch
key="$(cd "$context" && node -e '
  const hash = require("node:crypto").createHash("sha256");
  for (const path of process.argv.slice(1)) {
    hash.update(path + "\0").update(require("node:fs").readFileSync(path)).update("\0");
  }
  console.log(hash.digest("hex"));
' Dockerfile go.* e2e/* web/*)"
cache=".scratch/agent-image-$key"
if [[ -f "$cache" ]]; then
  image="$(cat "$cache")"
  if [[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]] && docker image inspect "$image" >/dev/null 2>&1; then
    node .github/scripts/worker-runtime.mjs "$image" >&2
    echo "$image"
    exit 0
  fi
fi
docker build --iidfile "$context/image.id" "$context" >&2 || {
  echo 'Could not prepare ticket tools. Check Docker Hub, nodejs.org, Go module proxy and npm access.' >&2
  exit 1
}
image="$(cat "$context/image.id")"
[[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo 'Docker returned no valid image ID.' >&2; exit 1; }
node .github/scripts/worker-runtime.mjs "$image" >&2
echo "$image" > "$cache"
echo "$image"
