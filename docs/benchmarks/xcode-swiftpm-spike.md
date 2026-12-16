# Xcode & SwiftPM Build Reuse Report (Apple Silicon `llbuild` GA)

Tracking issues:
- **Spike:** [#117](https://github.com/cdsap/agent-build-reuse/issues/117) (compat & discovery), [#118](https://github.com/cdsap/agent-build-reuse/issues/118) (`mtime` + exec-bit preservation & Git timestamp normalization), [#119](https://github.com/cdsap/agent-build-reuse/issues/119) (`macos` E2E workflow), [#120](https://github.com/cdsap/agent-build-reuse/issues/120) (`init` & spike report).
- **GA (`v0.3.0`):** [#126](https://github.com/cdsap/agent-build-reuse/issues/126) (safe workspace-internal relative symlinks across Archive, Sharded Archive & CAS), [#127](https://github.com/cdsap/agent-build-reuse/issues/127) (macOS Composite Action + `agent-build-reuse xcode [info|normalize-mtimes]`), [#128](https://github.com/cdsap/agent-build-reuse/issues/128) (live `macos-latest` E2E validation), [#129](https://github.com/cdsap/agent-build-reuse/issues/129) (published results & `v0.3.0` release).

---

## 1. Live GitHub Actions `macos-latest` Cross-VM E2E (`Xcode 26.6` & `Swift 6.3.3`)

Verified end-to-end across **3 separate fresh GitHub Actions `macos-latest` (`macos-26-arm64`) VMs** in [`.github/workflows/xcode-swiftpm-spike.yml`](../../.github/workflows/xcode-swiftpm-spike.yml) — **[Run `49687306748`](https://github.com/cdsap/agent-build-reuse/actions/runs/49687306748) (`3/3` jobs green)**:

- **Runner Environment:** `macos-26-arm64` (macOS `26.7.3`, Apple Silicon `arm64`), **`Xcode 26.6` (`17F113`)**, **`Swift 6.3.3`**, SDKs `macosx26.5` / `iphonesimulator26.5` / `iphoneos26.5`.
- **Project:** Deterministic **25 Swift library modules + dynamic library `DynKit` + `SwiftApp` executable** (`301` `.swift` source files), freshly cloned from a Git bundle at `/tmp/abr-workspace/swift-app` on every consumer VM.
- **Captured Checkpoints on Producer VM:**
  - **SwiftPM (`.build/`):** `1` artifact, `2,148` files, **`13.0 MB → 4.29 MB`** (`630 ms` archive pack).
  - **Xcode (`DerivedData`: `Build/Products`, `Build/Intermediates.noindex`, `SourcePackages`):** `3` artifacts, `2,515` files, **`19.9 MB → 5.00 MB`** (`546 ms` archive pack).

| Build System & Scenario (Fresh `macos-26-arm64` VMs) | ABR Restore | Build Phase (`swift` / `xcodebuild`) | Total Wall Time | Swift Compilations | Compiles Skipped | Verified Integrity |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| **SwiftPM — Clean Baseline** (`consumer-clean-macos`) | — | `6.16 s` (`13.82 s` wall) | `13.82 s` | `147` | baseline | Clean build |
| **SwiftPM — ABR Exact-Commit Restore** (`EXACT_COMMIT`) | `3.76 s` | **`2.14 s`** (`12.04 s` cold VM wall) | `15.83 s`\* | **`0 / 147`** | **`100.0%`** | `test -L .build/debug` ✅ · `+x` exec ✅ (`ABR_SWIFT_RESULT=-8224635116911141395`) |
| **SwiftPM — ABR +1 Swift Edit** (`Mod25File01.swift`, `ANCESTOR_FALLBACK`) | **`1.37 s`** | **`2.50 s`** (`6.75 s` wall) | **`8.15 s`** (`-41.0%`) | **`2 / 147`** | **`98.6%`** | Incremental rebuild of `Mod25` + `SwiftApp` |
| **Xcode (`xcodebuild`) — Clean Baseline** (`consumer-clean-macos`) | — | `18.06 s` (`32.24 s` on cold producer) | `18.06 s` | `428` | baseline | Clean `xcodebuild` |
| **Xcode (`xcodebuild`) — ABR Exact-Commit Restore** (`EXACT_COMMIT`) | `4.62 s` | `23.39 s`\* (`SWBBuildService` cold boot) | `28.06 s`\* | **`0 / 428`** | **`100.0%`** | `** BUILD SUCCEEDED **` with zero `SwiftCompile` invocations |
| **Xcode (`xcodebuild`) — ABR +1 Swift Edit** (`Mod25File01.swift`, `ANCESTOR_FALLBACK`) | **`1.17 s`** | `17.07 s` | `18.29 s` | **`5 / 428`** | **`98.8%`** | Only edited module + app recompiled |

> **\*Note on cold-VM startup overhead on small synthetic fixtures:** On a fresh `macos-26-arm64` VM, first-invocation `swift-build` manifest compilation took `~10.2 s` before `[0/1] Planning build` (after which the actual build completed in **`2.14 s`** with **`0` compilations**), and cold `xcodebuild`/`SWBBuildService` initialization + SDK stat cache generation took `~17–23 s` even when **`0/428` Swift files were compiled**. On real-world multi-minute iOS/macOS codebases (where Swift compilation takes minutes rather than ~6–10 seconds), eliminating **`100%` of exact-commit compilations** and **`98.6%–98.8%` of +1-file PR compilations** directly removes the compilation bottleneck.

---

## 2. Local Apple Silicon Warm-Host Benchmark (`25` Swift Modules + `SwiftApp`, `300` Files)

Measured on Apple Silicon (`arm64`, macOS `26.2`, `Apple Swift 6.3.3`, `llbuild`-backed `swift build`), capturing `.build/` (`2,143` files, `29.4 MB → 9.8 MB` compressed, `9.4 MB` store footprint) and restoring into a **brand-new `git clone`** at the matching workspace path (without cold-VM startup noise):

| Scenario (`25` Swift modules + `SwiftApp`, `300` `.swift` files) | Capture / Restore | `swift build` | **Total Time** | Swift Compilations | Speedup vs Clean |
| --- | ---: | ---: | ---: | ---: | ---: |
| **Clean `swift build`** | — | `21.22 s` (`20.36 s` compile) | **`21.22 s`** | `233` (`301` source files) | baseline |
| **ABR Exact-Commit Restore** (`--build-system swiftpm --normalize-git-mtimes`) | **`0.67 s`** (`673 ms` restore; `357 ms` capture) | **`1.80 s`** (`0.95 s` link/check) | **`2.49 s`** | **`0` compilations (`0/233`!)** | **`-88.3%` (`8.5×` faster)** |
| **ABR +1 Swift File Edit** (`Mod25File01.swift`, `ANCESTOR_FALLBACK`) | **`0.71 s`** (`710 ms`) | **`1.52 s`** (`1.10 s` incremental) | **`2.24 s`** | **`2` compilations (`Mod25File01.swift` + `main.swift`)** | **`-89.4%` (`9.5×` faster)** |

---

## 3. Technical Architecture & GA Capabilities (`v0.3.0`)

1. **`llbuild` (`build.db`) survives cross-VM `git clone` + APFS inode changes via Git `mtime` normalization:**
   - Unlike Gradle (which content-hashes source files via `fileHashes.bin`), SwiftPM and Xcode's `llbuild` (`build.db`) compare `(path, size, mtime)`.
   - Running `agent-build-reuse xcode normalize-mtimes` (or `--normalize-git-mtimes`) normalizes all Git-tracked source `mtime`s to commit timestamps (`gitid.NormalizeGitMtimes`, with `HEAD`-timestamp fallback for `depth=1` shallow clones) before producer build and before CI restore. Combined with exact output `mtime` (`os.Chtimes`) and `+x` executable-bit preservation across Archive, Sharded Archive, and CAS, both `swift build` and `xcodebuild` achieve **`0` exact-commit compilations** across separate macOS VMs.
2. **Safe workspace-internal relative symlinks ([#126](https://github.com/cdsap/agent-build-reuse/issues/126)):**
   - Dynamic `.framework` bundles (`MyLib.framework/Versions/Current -> A`) and SwiftPM convenience links (`.build/debug -> arm64-apple-macosx/debug`) are captured and restored in two passes (files first, symlinks second) across Archive, Sharded Archive, and CAS.
   - `ValidateSafeRelativeSymlink` strictly rejects absolute symlink targets (`UNSAFE_ABSOLUTE_SYMLINK`), targets escaping the workspace (`UNSAFE_SYMLINK_ESCAPE`), and symlinks targeting protected paths like `.git` or `src/` (`UNSAFE_SYMLINK_PROTECTED_TARGET`).
3. **Strict Apple toolchain compatibility pinning & `xcode` CLI ([#117](https://github.com/cdsap/agent-build-reuse/issues/117), [#127](https://github.com/cdsap/agent-build-reuse/issues/127)):**
   - `model.CompatibilityRequirements` pins `buildSystem`, `xcodeVersion`, `xcodeBuild`, `swiftVersion`, and `sdkVersion`, auto-detected on macOS via `xcodebuild -version` and `swift --version` (inspectable with `agent-build-reuse xcode info`).
   - Mismatched Xcode build numbers (e.g., `17F113` vs `17E100`) or Swift versions fail open before download (`INCOMPATIBLE_XCODE_BUILD` / `INCOMPATIBLE_SWIFT_VERSION`).
4. **Safe Xcode `DerivedData` scoping & quiescence:**
   - `--auto-discover-xcode --derived-data-path .abr-derived-data` captures only `Build/Products`, `Build/Intermediates.noindex`, and `SourcePackages` inside the workspace while excluding `Index.noindex/`, `Logs/`, `ModuleCache.noindex/`, `SDKStatCaches.noindex/`, `Previews/`, nested `.git` dirs, and `build.db-wal`/`-shm`.
   - `CheckXcodeQuiescence` refuses capture if a non-empty `build.db-wal` SQLite WAL file indicates an active `xcodebuild`/`SWBBuildService`/`swift-build` writer.
5. **Cross-platform macOS Composite Action & `init` onboarding ([#127](https://github.com/cdsap/agent-build-reuse/issues/127)):**
   - [`.github/actions/restore-checkpoint/action.yml`](../../.github/actions/restore-checkpoint/action.yml) supports `macos-latest` out of the box (portable timing without GNU `date`, auto-detected `os-family`/`os-arch`, `build-system: xcode|swiftpm`, `normalize-git-mtimes: true`, and Apple toolchain override inputs).
   - `agent-build-reuse init` auto-detects `*.xcodeproj`, `*.xcworkspace`, and `Package.swift` and generates a `macos-latest` workflow using the verified `darwin-arm64` static binary.

---

## 4. Operational Notes for iOS / macOS Teams

- **Workspace path matching:** Just like Gradle's `executionHistory.bin`, `llbuild` records absolute paths in `build.db`. Mount or checkout at a consistent path (e.g., `/tmp/abr-workspace/<repo>`) in both agent and CI environments.
- **iOS Simulator & Code Signing:** Simulator builds (`-destination 'generic/platform=iOS Simulator'` or `CODE_SIGNING_ALLOWED=NO`) work identically to macOS builds. Signed device/IPA builds reuse all Swift/ObjC compilation and naturally re-run only the final `CodeSign` phase on CI with runner signing credentials.
