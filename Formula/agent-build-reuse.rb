class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "0.6.0"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.6.0/agent-build-reuse-darwin-arm64"
      sha256 "cb04700c9d31b9b59d26139dd4fde9fb94b0670a9a294bf6f5acba31f4c1601c"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.6.0/agent-build-reuse-darwin-amd64"
      sha256 "184bfd75eca3ebebac8d0c3e4ac784d82d7c4e38b5d23f3f69e3f94543795166"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.6.0/agent-build-reuse-linux-arm64"
      sha256 "7b3df4db87c715c760cdc825cb6d9d0ba21127ecc8fe60d927c7aa5eff5aee1d"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.6.0/agent-build-reuse-linux-amd64"
      sha256 "270cd7078760a13f8e776a8b0ab1f54f5df296c55a12fa1e4fa257831a2f67d4"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
