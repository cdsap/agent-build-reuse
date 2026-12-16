class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "0.5.0"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.5.0/agent-build-reuse-darwin-arm64"
      sha256 "7fd7e4d974fe92bb6a8359915ab17b92e839cc92836dc2deee084751d6c25d58"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.5.0/agent-build-reuse-darwin-amd64"
      sha256 "0c039eb6fa987195b22879b6c2555ad518bcbdec533187705e190dd0927482ba"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.5.0/agent-build-reuse-linux-arm64"
      sha256 "60b8050ded29c79a53e0f804fe5bd379814bb694aff370abe0fb1ac9756a66bb"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.5.0/agent-build-reuse-linux-amd64"
      sha256 "2cc0dd4b6239a6cc4e57c01aa2ce48837a70eb7fb0461d0873ac9f8a38c0b9dd"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
