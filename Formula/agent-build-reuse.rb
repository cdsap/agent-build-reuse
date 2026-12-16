class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "0.3.1"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.3.1/agent-build-reuse-darwin-arm64"
      sha256 "8657439755328e2c9ff223339b865622c668c7641734b24db2d86a3db6ae8c11"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.3.1/agent-build-reuse-darwin-amd64"
      sha256 "3ebb9994eb309dd4b7ca8cb38e46aa9e2e1c22935f5fbb8d4980a9273687b066"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.3.1/agent-build-reuse-linux-arm64"
      sha256 "927f6cee9803d9dfdd69c1ecd99375116120d7155255af447704e74f2516bc13"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.3.1/agent-build-reuse-linux-amd64"
      sha256 "8792a11feb8877c0a118ba8187471c0fb3d0c23781fdee8bbbc2215ddec82b2d"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
