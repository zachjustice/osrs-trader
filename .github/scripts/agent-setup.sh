#!/usr/bin/env bash
# Print only the immutable image ID. The build context excludes the checkout,
# local credentials, provider settings and all ticket-controlled files.
set -euo pipefail
cd "$(dirname "$0")/../.."
read -r os cpus mem < <(docker info --format '{{.OSType}} {{.NCPU}} {{.MemTotal}}' 2>/dev/null) || true
[[ "${os:-}" == linux ]] || {
  echo "Install Docker and start a local Linux engine for isolated ticket workers." >&2
  exit 1
}
# Docker accepts --memory=4g on a smaller engine, so the isolation probe passes
# and the OOM killer later takes builds and Go tests. A 4 GiB VM reports a bit
# less than 4 GiB.
if (( cpus < 2 || mem < 3500 * 1024 * 1024 )); then
  echo "The Docker engine has $cpus CPUs and $((mem / 1024 / 1024)) MiB memory. Give it at least 2 CPUs and 4 GiB" \
    "(for Colima: colima stop && colima start --cpu 2 --memory 4)." >&2
  exit 1
fi
if [[ "${AGENT_EXCHANGE:-}" == 1 ]]; then
  if [[ ! "${AGENT_IMAGE:-}" =~ ^sha256:[0-9a-f]{64}$ ]] ||
      ! docker image inspect "$AGENT_IMAGE" >/dev/null 2>&1; then
    echo "For supervised exchange pin a local Docker image ID in AGENT_IMAGE." >&2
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
cp go.mod go.sum .github/scripts/worker-java.sh "$context/"
cp e2e/go.mod e2e/go.sum "$context/e2e/"
cp web/package.json web/package-lock.json "$context/web/"
# Only the trusted driver supplies executable Gradle inputs. Never copy the
# ticket checkout, local properties, Maven repository or Gradle user home.
plugin=runelite-plugin
mkdir -p "$context/$plugin/gradle/wrapper"
inputs=("$plugin"/{build.gradle,settings.gradle,gradle.lockfile,gradlew,gradle/verification-metadata.xml,gradle/wrapper/gradle-wrapper.{jar,properties}})
for input in "${inputs[@]}"; do
  cp "$input" "$context/$input"
done
mkdir -p .scratch
key="$(cd "$context" && node -e '
  const hash = require("node:crypto").createHash("sha256");
  for (const path of process.argv.slice(1)) {
    hash.update(path + "\0").update(require("node:fs").readFileSync(path)).update("\0");
  }
  console.log(hash.digest("hex"));
' Dockerfile worker-java.sh go.* e2e/* web/* "${inputs[@]}")"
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
  echo 'Could not prepare ticket tools. Check Docker Hub, nodejs.org, Go module proxy, npm, Debian, Gradle, RuneLite and Maven Central access.' >&2
  exit 1
}
image="$(cat "$context/image.id")"
[[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo 'Docker returned no valid image ID.' >&2; exit 1; }
node .github/scripts/worker-runtime.mjs "$image" >&2
echo "$image" > "$cache"
echo "$image"
