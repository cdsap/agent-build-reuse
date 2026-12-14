#!/usr/bin/env bash
# Reproducibly record all animated GitHub Pages walkthrough videos + posters with shot-scraper.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$REPO_ROOT"

command -v shot-scraper >/dev/null 2>&1 || {
  echo "Missing shot-scraper. Install with: uv tool install shot-scraper && shot-scraper install" >&2
  exit 1
}

mkdir -p site/videos

for sb in \
  site/storyboards/build-race-nowinandroid.yml \
  site/storyboards/benchmark-explorer.yml \
  site/storyboards/quickstart-workflow.yml; do
  echo "==> Recording $sb ..."
  shot-scraper video "$sb"
done

ls -lh site/videos/
