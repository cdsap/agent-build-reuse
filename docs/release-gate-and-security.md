# MVP Release Gate & Security Checklist (ABR-12)

This is the historical MVP decision record, including the M4 test-evidence deferral at that time. For current signed test-evidence measurements and v0.6.0 publication steps, see the [benchmark hub](benchmarks/README.md) and [v0.6.0 release guide](releases/v0.6.0.md).

**Issue:** [ABR-12 (#12)](https://github.com/cdsap/agent-build-reuse/issues/12)  
**Benchmark evidence:** [ABR-02 Spike Report](benchmarks/abr-02-incremental-transfer-spike.md)  
**Automated E2E validation:** [`EndToEndAgentToCiValidationTest.kt`](../gradle-integration/src/test/kotlin/io/github/cdsap/agentbuildreuse/gradle/EndToEndAgentToCiValidationTest.kt)

## 1. Separate Release Decisions by Capability

| Capability | Release Gate Decision | Default State | Required Guardrails |
|---|---|---|---|
| **Native Gradle Build Cache staging & deferred promotion** (ABR-03..ABR-06) | **APPROVED (MVP)** | Opt-in via `-PagentBuildReuse.stagingCache.enabled=true` | Repository-scoped HTTP cache; zero upstream writes during iterations; fresh-workspace final validation default |
| **Project-state `OUTPUTS_ONLY` capture & restore** (ABR-07, ABR-09) | **APPROVED (MVP)** | Opt-in via `--profile outputs-only` | Explicit path allowlist; SHA-256 verification; transactional restore; fail-open fallback |
| **Project-state `INCREMENTAL_EXPERIMENTAL` history transfer** (ABR-02, ABR-07) | **EXPERIMENTAL OPT-IN ONLY** | **Disabled by default** (`--allow-experimental-history` required) | Strict `requiresSameWorkspacePath = true`, exact Gradle/JDK/OS/arch/plugin versions, quiesced producer capture (17-byte `.lock` state headers) |
| **Test-class attestation skipping** (ABR-10) | **DEFERRED TO M4** | **Disabled by default** | Separate correctness hardening and cache isolation required |

## 2. Supported Matrix (MVP Release Candidate)

- **Gradle:** `9.7.1` (tested with Configuration Cache enabled and disabled)
- **JDK:** Java 17 toolchain (verified on Temurin 17 Linux `ubuntu-latest` CI and Temurin 21 macOS `arm64`)
- **Build languages:** Java & Kotlin JVM (`2.4.0` / `2.1.10`); Android multi-module fixture pinned at AGP `8.9.1`, `compileSdk 35`
- **OS / Arch:** Linux (`amd64`) and macOS (`arm64`) for native cache promotion and `OUTPUTS_ONLY`; same-OS/same-arch/same-path required for `INCREMENTAL_EXPERIMENTAL`

## 3. Feature Flags & Emergency Disable / Recovery

- **Disable Gradle settings plugin immediately:** `-PagentBuildReuse.enabled=false`
- **Disable staging build cache (return to standard Gradle cache):** omit `-PagentBuildReuse.stagingCache.enabled=true`
- **Bypass Git hooks:** `git commit --no-verify` / `git push --no-verify` (normal CI continues unaffected)
- **Uninstall Git hooks (restores original user hooks):** `agent-build-reuse hooks uninstall`
- **Fail-open CI restore:** `agent-build-reuse restore` exits `0` and falls back to normal Gradle execution whenever remote storage is unreachable, unsigned/untrusted, missing, or mismatched (e.g., synthetic PR merge commits).

## 4. Pre-Release Security Checklist

- [x] **No secrets in journals, manifests, or artifacts:** `ArgumentRedactor` strips sensitive CLI properties/flags and URL credentials; capture excludes `.env*`, `*.pem`, `*.key`, `credentials.json`, `.git/`.
- [x] **Repository & namespace isolation:** Strict identifier validation rejects path traversal (`..`, `/`, `\`, drive letters); `ScopedHttpCheckpointServer` enforces per-repository/namespace bearer tokens (`403` on cross-repo access).
- [x] **Least-privilege role separation:** `PRODUCER_WRITE`, `PROMOTER_BIND`, and `CI_READ` roles are separated; CI consumers never hold write tokens.
- [x] **Integrity & provenance separated:** SHA-256 content-addressing detects corruption (`CorruptedBlobException`); HMAC-SHA256 `ManifestSigner` authenticates trusted infrastructure publication (`UntrustedManifestException` on forged/missing signatures).
- [x] **Complete-before-publish invariant:** Server rejects checkpoint publication (`412`) if any referenced blob is missing; `HttpCachePromoter` refuses to publish a checkpoint if any native cache upload fails.
- [x] **Safe archive extraction:** Pre-extraction SHA-256 check, zip-bomb byte/entry caps, symlink/traversal rejection, protected source/config collision blocking, and transactional rollback swap.
- [x] **Untrusted fork PR protection:** Sample GitHub Actions workflow guards restore/token access to same-repository builds only (`docs/examples/github-actions-agent-to-ci.yml`).

## 5. Known Limitations

- `INCREMENTAL_EXPERIMENTAL` execution-history transfer is non-portable across different checkout paths (empirically verified in ABR-02).
- `agent-build-reuse run` source before/after checks cannot detect a concurrent writer that edits and reverts a file mid-build; trusted exclusive workspace ownership is assumed during validation.
- Android multi-module benchmarking requires a Linux runner with Android SDK (`benchmarks/docker/Dockerfile.android`).
