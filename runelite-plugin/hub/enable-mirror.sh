#!/usr/bin/env bash
# Maintainer only, after the approved plugin license and workflow land on main.
set -euo pipefail
source_repo=zachjustice/quality-flipping-algorithm
mirror=$source_repo-plugin
gh api "repos/$source_repo/contents/runelite-plugin/LICENSE?ref=main" --jq .size | grep -Eq '^[1-9][0-9]*$'
gh workflow view plugin-mirror.yml -R "$source_repo" --yaml >/dev/null
gh repo create "$mirror" --public --description "Generated RuneLite plugin source from $source_repo. Please contribute upstream."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
ssh-keygen -q -t ed25519 -N '' -C "$mirror" -f "$work/key"
gh repo deploy-key add "$work/key.pub" --allow-write --title 'QFA source mirror' -R "$mirror"
gh secret set PLUGIN_MIRROR_KEY -R "$source_repo" < "$work/key"
gh variable set PLUGIN_MIRROR_ENABLED -b true -R "$source_repo"
gh workflow run plugin-mirror.yml --ref main -R "$source_repo"
