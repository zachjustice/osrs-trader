#!/usr/bin/env bash
# Run from the monorepo root. No GitHub access or credentials required.
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
hub="$PWD/runelite-plugin/hub"
export GIT_AUTHOR_NAME=Test GIT_AUTHOR_EMAIL=test@example.org
export GIT_COMMITTER_NAME=Test GIT_COMMITTER_EMAIL=test@example.org
git init -q -b main "$work/source"
git archive HEAD runelite-plugin | tar -x -C "$work/source"
cd "$work/source"
plugin=runelite-plugin
rm -f "$plugin/LICENSE"
touch "$plugin/src/main/resources/state.db" "$plugin/src/main/java/logs.txt" web.go
git add -f .
git commit -qm unlicensed
result=0
"$hub/preflight.sh" HEAD "$work/unlicensed" || result=$?
[[ $result == 2 ]]
echo 'Local fixture only' > "$plugin/LICENSE"
git add .
git commit -qm licensed
echo 'dirty' > "$plugin/README.md"
"$hub/preflight.sh" HEAD "$work/export"
diff -r -x LICENSE -x QFA-LICENSE.txt "$work/unlicensed" "$work/export"
cmp "$work/export/LICENSE" "$work/export/src/main/resources/META-INF/QFA-LICENSE.txt"
cd "$work/export"
[[ ! -e web.go && ! -e src/main/resources/state.db && ! -e src/main/java/logs.txt ]]
[[ ! -e gradle && ! -e build && ! -e src/test ]]
git init -q --bare -b main "$work/remote"
cd "$work/source"
publish() {
    cp -R "$work/export" "$work/next"
    "$hub/mirror.sh" "$work/next" "$(git rev-parse HEAD)" "$work/remote"
    mv "$work/next" "$work/$1"
}
publish first
git commit -qm unrelated --allow-empty
publish repeat
[[ $(git -C "$work/remote" rev-list --count HEAD) == 1 ]]
mv "$work/export/README.md" "$work/export/renamed.md"
publish changed
git clone -q "$work/remote" "$work/check"
diff -r -x .git "$work/export" "$work/check"
[[ $(git -C "$work/check" rev-list --count HEAD) == 2 ]]
