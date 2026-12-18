#!/bin/bash
# Run in a new private directory on the VM's own filesystem.
set -euo pipefail
export HOME=$PWD
export CLOVE_NO_BACKGROUND_MEASURE=1
unset GIT_DIR GIT_WORK_TREE GIT_CONFIG_GLOBAL
mkdir seed
cd seed
git init -q -b main
echo original > tracked
echo node_modules > .gitignore
git add .
git -c user.name=test -c user.email=test@example.invalid commit -qm base
clove config set base main
clove config set image_size 1G
clove config set fetch false
cat >> "$HOME/.config/clove/repos/seed.toml" <<'CONFIG'
[[add_step]]
name="install"
warm="mkdir -p node_modules/example && echo original > node_modules/example/index.js"
CONFIG
clove init -y
