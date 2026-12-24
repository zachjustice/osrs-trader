#!/usr/bin/env bash
# From a trusted driver checkout, exercise committed HEAD in three fresh
# workers. The benchmark harness substitutes a scripted provider locally.
set -euo pipefail
cd "$(dirname "$0")/../.."
image=$(bash .github/scripts/agent-setup.sh)
spec=$(mktemp)
trap 'rm -f "$spec" "$spec.log"' EXIT
node - "$image" > "$spec" <<'JS'
const tasks = {
  // Parse the whole block before Gradle can read the shell's stdin.
  plugin: `(
    cd runelite-plugin
    ./gradlew --offline build
    ./gradlew --offline panelPreview -Pout=/tmp/panel.png
    python3 -c 'import struct; b = open("/tmp/panel.png", "rb").read(24); assert b[:8].hex() == "89504e470d0a1a0a" and struct.unpack(">II", b[16:]) == (242, 600)'
    bash verify-inputs.test.sh
    echo "offline preview and input checks complete"
  )`,
  go: "go test -count=1 ./internal/taxes",
  web: "cd web && agent-web-install && npm run typecheck",
};
console.log(JSON.stringify({ name: "offline", readOnly: true, image: process.argv[2], driver: process.cwd(), tasks }));
JS
PAIRS=0 node .github/scripts/benchmark-worker.mjs . "$spec" | tee "$spec.log"
grep -Fq 'offline preview and input checks complete' "$spec.log" || {
  echo "Plugin worker stopped before verifying the preview and input checks" >&2
  exit 1
}
