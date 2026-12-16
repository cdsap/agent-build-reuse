# v0.5.0 validation and release checklist

This is release preparation for [issue #160](https://github.com/cdsap/agent-build-reuse/issues/160), not a publication record. The checked-in formula and install examples still reference v0.4.1. Do not change those references or move the floating `v0` tag until the v0.5.0 assets have been published and verified.

## Evidence required before release

- [ ] Run `./gradlew check` and the release workflow's Go vet and race checks on the exact release candidate.
- [ ] Verify direct `gs://` capture, checkpoint publication, commit binding and restore using an authorized disposable bucket prefix. Record the source commit, CLI version, runner/toolchain, restored bytes and build outcomes. Require `restored=true` and `EXACT_COMMIT`; a zero exit code alone is insufficient because restore can fail open. Check restored content and run the consumer build. Use separate producer-write and consumer-read permissions; test public-key verification with Ed25519 and rejection of an untrusted signature. Do not put tokens or private keys in logs or evidence.
- [ ] Record fresh benchmark evidence from the Android, Xcode stacked CompilationCache, Rust and CMake/Ninja workflows. Preserve clean, native/naive cache, exact-commit and edited-source workloads separately, with run URLs and toolchain versions. Include restore time in comparisons. The current Android results used Cloud Run plus GCS; signed-URL offload does not establish a serverless direct-bucket E2E result.
- [ ] Confirm MCP initialization, tool listing and a workspace operation with the candidate CLI. Start the client in the repository workspace and configure the stdio server as shown in the site's MCP quickstart.

Relevant workflows:

- [Android](../.github/workflows/gcp-e2e-nowinandroid.yml)
- [Xcode same-VM CompilationCache comparison](../.github/workflows/xcode-samevm-ios-benchmark.yml)
- [Rust](../.github/workflows/rust-cargo-benchmarks.yml)
- [CMake/Ninja](../.github/workflows/cmake-ninja-benchmarks.yml)

These workflows are evidence entry points, not proof of new completed runs. The CMake/Ninja workflow uses local storage; it does not validate GCS transport.

## Site recordings

The three [storyboards](../site/storyboards/) cover Android, Xcode stacked CompilationCache, Rust, the CMake/Ninja capture workflow, Ed25519 and MCP. CMake/Ninja currently has a workflow example rather than published timing data. Add measured figures only after the benchmark gate above succeeds.

After updating the README, benchmark reports and site with verified candidate results, run from the repository root in an environment with `shot-scraper` and its browser installed:

```bash
node --test scripts/tests/site-quickstart.test.cjs
./scripts/record-site-videos.sh
```

- [ ] Re-record all three `.webm` clips and `.png` posters. Updating a storyboard does not update an existing clip.
- [ ] Watch each clip, verify every selector resolves, and inspect desktop and mobile quickstart layout. Keep evidence labels consistent with the actual benchmark version and transport.

## Publication handoff

These steps require a release owner with publication authority; local preparation does not execute them.

1. Tag the validated candidate `v0.5.0`. The [release workflow](../.github/workflows/release.yml) builds CLI/server assets for Linux and macOS on amd64/arm64, publishes `SHA256SUMS.txt` and the GitHub release, then publishes the server image. Wait for both jobs to succeed and verify the CLI reports the expected version.
2. Run `./scripts/update-homebrew-formula.sh v0.5.0` against the published checksums, review all four URLs/digests, and verify Homebrew installation and `agent-build-reuse version`. Never substitute checksums from an unrelated local build.
3. Update pinned CLI examples, the site release links and release label to v0.5.0. Update both composite actions' default CLI versions if they still pin the previous release. Keep historical benchmark version references intact.
4. Move the floating `v0` tag to the validated commit containing the intended composite actions. Verify its remote target.
5. Publish the site through the [Pages workflow](../.github/workflows/pages.yml). Verify the live release links, quickstart examples, video playback and downloads.

## Current preparation status

Live GCP verification, new benchmark runs, video regeneration, release/tag publication, Homebrew synchronization and live Pages verification remain outstanding. No credentials were inspected for this preparation. Run credentialed validation in an explicitly authorized environment; the local source and mocked transport tests do not satisfy these gates.
