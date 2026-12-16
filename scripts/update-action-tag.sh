#!/usr/bin/env bash
# Run only after binaries and container publication have succeeded.
set -euo pipefail
TAG="${1:?stable release tag required}"
[[ "$TAG" =~ ^v0\.[0-9]+\.[0-9]+$ ]] || { echo 'Expected stable v0.x.y tag' >&2; exit 1; }
git fetch origin '+refs/tags/*:refs/tags/*'
LATEST=$(git tag --list 'v0.*' | LC_ALL=C sort -V | awk '/^v0\.[0-9]+\.[0-9]+$/ { latest=$0 } END { print latest }')
if [[ "$TAG" != "$LATEST" ]]; then
  echo "Keeping v0 unchanged: $TAG is older than $LATEST"
  exit 0
fi
TARGET=$(git rev-parse "refs/tags/$TAG^{commit}")
OLD=$(git ls-remote origin refs/tags/v0 | cut -f1)
git push "--force-with-lease=refs/tags/v0:$OLD" origin "$TARGET:refs/tags/v0"
