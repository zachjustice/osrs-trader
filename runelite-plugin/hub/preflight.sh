#!/usr/bin/env bash
# Run from the repository root. Only build trusted revisions.
set -euo pipefail
revision=$(git rev-parse --verify --end-of-options "${1:?expected revision}^{commit}")
out=${2:?expected new output directory}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "Preparing $revision"
# Keep Gradle inputs, tests and build products out of the public tree.
mkdir "$out"
icon=src/main/resources/com/qualityflippingalgorithm/icon.png
notices=src/main/resources/META-INF/QFA-NOTICES.txt
git archive "$revision:runelite-plugin" 'src/main/java/*.java' "$icon" "$notices" \
    README.md runelite-plugin.properties | tar -x -C "$out"
if [[ -n $(find "$out" -type l -print -quit) ]]; then
    echo "Unexpected symbolic link" >&2
    exit 1
fi
cp "$out/$icon" "$out/icon.png"
if git cat-file -e "$revision:runelite-plugin/LICENSE" 2>/dev/null; then
    git show "$revision:runelite-plugin/LICENSE" > "$out/LICENSE"
    cp "$out/LICENSE" "$out/src/main/resources/META-INF/QFA-LICENSE.txt"
fi

# Compile exactly the exported tree with the selected revision's verified dependencies.
git archive "$revision:runelite-plugin" gradlew gradle gradle.lockfile build.gradle settings.gradle |
    tar -x -C "$work"
cp -R "$out/." "$work/"
cat "$here/verify.gradle" >> "$work/build.gradle"
(cd "$work" && bash gradlew verifyHub)

status=0
if [[ ! -s "$out/LICENSE" ]]; then
    echo "BLOCKED: missing maintainer-approved runelite-plugin/LICENSE" >&2
    status=2
fi
if grep -rnE '\.menuAction[[:space:]]*\(|new (Gson(Builder)?|OkHttpClient(\.Builder)?)[[:space:]]*\(|Thread\.sleep\(|\.interrupt\(' "$out/src/main/java"; then
    echo "BLOCKED: inspect possible forbidden API calls above" >&2
    status=2
fi
echo "Review required: paid limits, external data and loopback listener, Filepath.Unchecked,"
echo "manual GE interactions, quality-flipping-algorithm identity, redistribution rights and notices."
echo "See runelite-plugin/hub/README.md. Local checks do not confer Hub approval."
exit "$status"
