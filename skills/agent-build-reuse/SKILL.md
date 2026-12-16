---
name: agent-build-reuse
description: Reuse verified coding-agent build outputs (Gradle/Android, Xcode/SwiftPM, Rust Cargo, CMake/Ninja) across remote CI runners with Ed25519 signing, sharded archives, and fail-open restore.
---

# agent-build-reuse Skill

Use this skill whenever working in a repository configured with `agent-build-reuse` so CI skips redundant compilation, packaging, and already-verified tests.

## MCP Server Setup (Claude Code / Codex / Cursor / Antigravity)

Register the zero-dependency stdio MCP server:

```json
{
  "mcpServers": {
    "agent-build-reuse": {
      "command": "agent-build-reuse",
      "args": ["mcp"]
    }
  }
}
```

Exposed tools:
- `abr_doctor` — detects build system (`gradle`, `xcode`, `swiftpm`, `rust`, `ninja`), repo ID, and Git HEAD/tree identity.
- `abr_session_status` — inspects active ABR session and tracked build invocations.
- `abr_run` — runs build commands under ABR tracking without writing to shared CI caches.
- `abr_capture` — captures sharded outputs (`--bundle-shards 16`, `--compression auto|fast|none`, `--include-compilation-cache`) and publishes + binds a signed checkpoint to `HEAD`.
- `abr_restore_preview` — previews or restores a verified checkpoint for a commit.
- `abr_keygen` — generates an asymmetric Ed25519 keypair for zero-secret fork-safe CI verification.

## Ecosystem Quick Reference

### 1. Gradle & Android (Stacked on `setup-gradle`)
```bash
agent-build-reuse session start
agent-build-reuse run -- ./gradlew :app:assemble --build-cache
git commit -m "Implement change"
agent-build-reuse project-state capture \
  --profile incremental-experimental --quiesce \
  --auto-discover-gradle --bundle-shards 16 \
  --remote "$ABR_SERVER_URL" --signing-private-key "$AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY" \
  --publish-checkpoint --bind-commit HEAD
```

### 2. Xcode & SwiftPM (Stacked with Xcode 26 Compilation Cache)
Always normalize Git source `mtime`s before building so `llbuild` (`build.db`) survives cross-VM `git clone`:
```bash
agent-build-reuse xcode normalize-mtimes
xcodebuild -scheme App -destination 'generic/platform=iOS Simulator' \
  -derivedDataPath .abr-derived-data COMPILATION_CACHE_ENABLE_CACHING=YES build
agent-build-reuse project-state capture \
  --profile outputs-only --build-system xcode \
  --auto-discover-xcode --derived-data-path .abr-derived-data --include-compilation-cache \
  --bundle-shards 16 --remote "$ABR_SERVER_URL" \
  --publish-checkpoint --bind-commit HEAD
```

### 3. Rust (`cargo` / `target/`)
```bash
agent-build-reuse rust normalize-mtimes
cargo build
agent-build-reuse project-state capture \
  --profile outputs-only --build-system rust \
  --auto-discover-rust --bundle-shards 16 \
  --remote "$ABR_SERVER_URL" --publish-checkpoint --bind-commit HEAD
```

### 4. Asymmetric Ed25519 Signing (Zero-Secret Fork-Safe CI)
1. Run `agent-build-reuse keygen` once.
2. Keep `AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY=ed25519-priv:...` **only** on producer agents.
3. Put `AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY=ed25519-pub:...` in GitHub Actions repository variables (`vars.ABR_SIGNING_PUBLIC_KEY`) and Cloud Run (`ABR_SIGNING_PUBLIC_KEY`). CI needs **zero secrets** to verify signatures.
