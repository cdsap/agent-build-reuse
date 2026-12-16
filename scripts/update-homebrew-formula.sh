#!/usr/bin/env bash
# Regenerates Formula/agent-build-reuse.rb from a published GitHub Release's SHA256SUMS.txt.
set -euo pipefail

TAG="${1:?Usage: $0 vX.Y.Z}"
VER="${TAG#v}"
REPO="${ABR_RELEASE_REPO:-cdsap/agent-build-reuse}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FORMULA="${SCRIPT_DIR}/../Formula/agent-build-reuse.rb"

SUMS="$(curl -fsSL "https://github.com/${REPO}/releases/download/${TAG}/SHA256SUMS.txt")"

sha_for() {
  local asset="$1"
  printf '%s\n' "$SUMS" | awk -v a="$asset" '$2 == a {print $1; exit}'
}

DARWIN_ARM64="$(sha_for agent-build-reuse-darwin-arm64)"
DARWIN_AMD64="$(sha_for agent-build-reuse-darwin-amd64)"
LINUX_ARM64="$(sha_for agent-build-reuse-linux-arm64)"
LINUX_AMD64="$(sha_for agent-build-reuse-linux-amd64)"

for v in "$DARWIN_ARM64" "$DARWIN_AMD64" "$LINUX_ARM64" "$LINUX_AMD64"; do
  if [[ -z "$v" ]]; then
    echo "Failed to resolve all 4 CLI SHA256 checksums for ${TAG}" >&2
    exit 1
  fi
done

cat > "$FORMULA" <<EOF
class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "${VER}"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${TAG}/agent-build-reuse-darwin-arm64"
      sha256 "${DARWIN_ARM64}"
    else
      url "https://github.com/${REPO}/releases/download/${TAG}/agent-build-reuse-darwin-amd64"
      sha256 "${DARWIN_AMD64}"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${TAG}/agent-build-reuse-linux-arm64"
      sha256 "${LINUX_ARM64}"
    else
      url "https://github.com/${REPO}/releases/download/${TAG}/agent-build-reuse-linux-amd64"
      sha256 "${LINUX_AMD64}"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
EOF

echo "Updated ${FORMULA} for ${TAG}"
