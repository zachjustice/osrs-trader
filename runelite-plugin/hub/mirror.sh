#!/usr/bin/env bash
# Run only on a fresh, verified export. Never attach the monorepo history.
set -euo pipefail
cd "${1:?export directory}"
source_sha=${2:?source commit}
remote=${3:?mirror URL}
[[ -s LICENSE && -f runelite-plugin.properties && ! -e .git ]]
git init -q -b main
git remote add origin "$remote"
git fetch --no-tags origin
if git show-ref --verify --quiet refs/remotes/origin/main; then
    git update-ref HEAD refs/remotes/origin/main
fi
git add --force --all
if ! git diff --cached --quiet; then
    git -c user.name='github-actions[bot]' \
        -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
        commit -qm "Mirror zachjustice/quality-flipping-algorithm@$source_sha"
    git push origin HEAD:refs/heads/main
fi
echo "commit=$(git rev-parse HEAD)"
