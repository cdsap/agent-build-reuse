class AgentBuildReuse < Formula
  desc "Reuse coding-agent Gradle, Xcode, SwiftPM, and Rust builds in CI"
  homepage "https://cdsap.github.io/agent-build-reuse/"
  version "0.4.1"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.1/agent-build-reuse-darwin-arm64"
      sha256 "b74c238f9988634717999ba3526dfa2004e96de34b1890b4e61e6e516d4b7961"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.1/agent-build-reuse-darwin-amd64"
      sha256 "b675cae32e8a8cbec69482a6e5ea8fa92884356cb09b77dd7a7857fc0e2ca0a4"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.1/agent-build-reuse-linux-arm64"
      sha256 "c0bc817d1413700e3b16e4998b48b4db6c5ac69de955bcf5ec338c6c5614b4f9"
    else
      url "https://github.com/cdsap/agent-build-reuse/releases/download/v0.4.1/agent-build-reuse-linux-amd64"
      sha256 "1311add963fb63a022e541903518d06a4fa363ff5abef0aec2f00a83cd87e360"
    end
  end

  def install
    bin.install Dir["agent-build-reuse-*"].first => "agent-build-reuse"
  end

  test do
    assert_match "agent-build-reuse", shell_output("#{bin}/agent-build-reuse version")
  end
end
