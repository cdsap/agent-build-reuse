# agent-build-reuse

A coding agent builds the project in a remote workspace. CI checks out the same commit and builds it again. This tool saves that build and restores it in CI. CI then runs the build it already runs.

It works with Gradle, Xcode, SwiftPM, Rust, CMake, Go, and Node. The current release is [v0.6.0](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.6.0). License: Apache-2.0.

The short walkthrough is the [site](https://cdsap.github.io/agent-build-reuse/).

## Install

On macOS or Linux:

```bash
brew tap cdsap/agent-build-reuse https://github.com/cdsap/agent-build-reuse
brew install agent-build-reuse
```

Windows, macOS, and Linux binaries are on the [v0.6.0 release](https://github.com/cdsap/agent-build-reuse/releases/tag/v0.6.0).

## Use

Generate a key once. The private key stays on the agent. CI gets only the public key.

```bash
agent-build-reuse keygen
```

That prints `AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY` for the agent and `AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY` for CI. Point `ABR_SERVER_URL` at a `gs://` or `s3://` prefix, or at the optional server. After a real build, publish a checkpoint for that commit. This example captures outputs in `build/bin`:

```bash
agent-build-reuse project-state capture \
  --repo org/repo \
  --remote "$ABR_SERVER_URL" \
  --path build/bin \
  --publish-checkpoint \
  --bind-commit HEAD
```

Capture requires output selection. Replace `build/bin` with an existing output directory relative to the repository root, repeat `--path` for multiple directories, or use an ecosystem discovery flag such as `--auto-discover-gradle`. See the [CLI reference](cli/README.md) for each build system.

On CI, restore, then run the normal build. A miss does not replace that build.

```bash
agent-build-reuse restore \
  --repo org/repo \
  --commit "$GITHUB_SHA" \
  --remote "$ABR_SERVER_URL"
```

`agent-build-reuse doctor` checks the setup. Gradle execution history stays off unless you pass `--allow-experimental-history`. A normal restore does not skip tests. Commands for each build system are in the [CLI reference](cli/README.md).

## What was measured

On Now in Android (`:app:assembleDemoDebug`, GitHub Actions Linux), a warm local Gradle cache took 31.0 s and the restored checkpoint took 25.8 s. That run used CLI v0.1.2. The other comparisons, including the ones where a restore was slower, are in the [benchmark hub](docs/benchmarks/README.md).

## More

- [CLI and server](cli/README.md)
- [Benchmark hub](docs/benchmarks/README.md)
- [v0.6.0 notes](docs/releases/v0.6.0.md)
