#!/usr/bin/env bash
# Bump VERSION (patch by default) and sync the plugin manifest.
#   ./scripts/bump-version.sh [patch|minor|major]
set -euo pipefail
cd "$(dirname "$0")/.."
level="${1:-patch}"
cur=$(tr -d '[:space:]' < VERSION)
IFS=. read -r major minor patch <<<"$cur"
case "$level" in
  major) major=$((major + 1)); minor=0; patch=0 ;;
  minor) minor=$((minor + 1)); patch=0 ;;
  patch) patch=$((patch + 1)) ;;
  *) echo "usage: $0 [patch|minor|major]" >&2; exit 1 ;;
esac
new="$major.$minor.$patch"
printf '%s\n' "$new" > VERSION
./scripts/sync-version.sh
echo "VERSION: $cur -> $new"
