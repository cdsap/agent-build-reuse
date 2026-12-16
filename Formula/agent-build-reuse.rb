class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "0.4.0"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.0/agent-build-reuse-darwin-arm64"
      sha256 "9aa3ad52f2c68b1a4af53dd900154b4158a8520b5a367b3e15b28203686de907"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.0/agent-build-reuse-darwin-amd64"
      sha256 "2cb6331acadf1aed12e7e1691aa3f3194cd2f9b5a696cb959ed77a1ed7a4aa98"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.0/agent-build-reuse-linux-arm64"
      sha256 "dc0f6a8edc6d5f4cc036bbd49587ddb744acff369c98b6eb6ad104aad119e8d1"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.0/agent-build-reuse-linux-amd64"
      sha256 "3ead412afa479ae5cc43551c794f7259fd11db1c7980ca74f21952da57422af5"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
