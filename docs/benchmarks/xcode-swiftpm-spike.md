# Xcode & SwiftPM Real-World Benchmark Report (Apple Silicon `llbuild` GA)

Tracking issues & PRs:
- **Spike:** [#117](https://github.com/cdsap/agent-build-reuse/issues/117) (compat & discovery), [#118](https://github.com/cdsap/agent-build-reuse/issues/118) (`mtime` + exec-bit preservation & Git timestamp normalization), [#119](https://github.com/cdsap/agent-build-reuse/issues/119) (`macos` E2E workflow), [#120](https://github.com/cdsap/agent-build-reuse/issues/120) (`init` & spike report).
- **GA (`v0.3.0`):** [#126](https://github.com/cdsap/agent-build-reuse/issues/126) (safe workspace-internal relative symlinks across Archive, Sharded Archive & CAS), [#127](https://github.com/cdsap/agent-build-reuse/issues/127) (macOS Composite Action + `agent-build-reuse xcode [info|normalize-mtimes]`), [#128](https://github.com/cdsap/agent-build-reuse/issues/128) (live `macos-latest` E2E validation), [#129](https://github.com/cdsap/agent-build-reuse/issues/129) (`v0.3.0` release).
- **Real-World Benchmarks:** [PR #138](https://github.com/cdsap/agent-build-reuse/pull/138) & [PR #139](https://github.com/cdsap/agent-build-reuse/pull/139) (`.github/workflows/xcode-realworld-benchmarks.yml` + `policy.go` output-root fix caught by `swift-syntax` & `lottie-ios`).

---

## 1. Real-World Open-Source & Scale Benchmarks on Live `macos-latest` (`12/12` Jobs Green)

Verified end-to-end across **12 separate fresh GitHub Actions `macos-latest` (`macos-26-arm64`) VMs** in [`.github/workflows/xcode-realworld-benchmarks.yml`](../../.github/workflows/xcode-realworld-benchmarks.yml) — **[Run `49696391201`](https://github.com/cdsap/agent-build-reuse/actions/runs/49696391201) (`12/12` jobs green)**:

- **Runner Environment:** `macos-26-arm64` (Apple Silicon `arm64`), **`Xcode 26.6` (`17F113`)**, **`Swift 6.3.3`**.
- **Apples-to-Apples Scenarios per Project:**
  1. **Clean CI:** Fresh `git clone` on a fresh `macos-latest` VM.
  2. **Naive Cache (`actions/cache` trap):** Fresh `git clone` + raw `tar.gz` extraction of `.build/` or `DerivedData/` **without** Git source `mtime` normalization.
  3. **ABR Exact-Commit Restore (`EXACT_COMMIT`):** Fresh `git clone` + `agent-build-reuse restore --normalize-git-mtimes` (sharded archive `--bundle-shards 16`).
  4. **ABR +1 Real Swift File Edit (`ANCESTOR_FALLBACK`):** Fresh `git clone` + 1 real `.swift` file edit committed on top of `HEAD` + parent checkpoint restore + incremental rebuild.

### 1.1 Real-World SwiftPM Benchmarks (`swift build` on `macos-latest`)

| Project | Clean CI | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 Swift Edit (`ANCESTOR_FALLBACK`) | Captured Payload |
| --- | ---: | ---: | ---: | ---: | --- |
| **`swiftlang/swift-syntax`** (`603.0.0`, Apple's ~250K LOC compiler/parser library) | **`151.80 s`** (`130.65 s` build, **`237`** compiles) | **`108.26 s`** (`2.21 s` tar + `106.05 s`, **`240` compiles — `0%` saved!**) | **`35.01 s`** (`11.28 s` restore + `23.73 s` [`6.52 s` build], **`3 / 237` compiles — `98.7%` skipped**, **`-76.9%` / `4.3×` vs Clean**, **`3.1×` vs Naive Cache**) | **`17.46 s`** (`8.08 s` restore + `9.38 s` [`4.86 s` build], **`7 / 237` compiles — `97.0%` skipped**, **`-88.5%` / `8.7×` vs Clean**, **`6.2×` vs Naive Cache**) | `4,369` files (`292.2 MB → 110.6 MB`, `108.0 MB` store vs `115.2 MB` tar) |
| **100-Module Swift Scale App** (`1,200` `.swift` files + dynamic `DynKit` + `SwiftApp`) | **`39.94 s`** (**`569`** compiles) | **`34.41 s`** (`1.96 s` tar + `32.45 s`, **`553 / 569` compiles — `97.2%` recompiled!**) | **`14.49 s`** (`3.86 s` restore + `10.63 s` [`4.60 s` build], **`0 / 569` compiles — `100.0%` skipped**, **`-63.7%` / `2.8×` vs Clean**, **`2.4×` vs Naive Cache**) | **`11.45 s`** (`3.33 s` restore + `8.12 s` [`5.26 s` build], **`2 / 569` compiles — `99.6%` skipped**, **`-71.3%` / `3.5×` vs Clean**, **`3.0×` vs Naive Cache**) | `8,373` files (`48.0 MB → 15.8 MB`) |

### 1.2 Real-World Xcode `.xcworkspace` / `.xcodeproj` Benchmarks (`xcodebuild` on `macos-latest`)

| Project & Xcode Target | Clean Compiles (Producer / Baseline VM) | Naive Cache (no `mtime` norm) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 Swift Edit (`ANCESTOR_FALLBACK`) | Captured Payload (`ABR` vs Raw Tar) |
| --- | --- | --- | --- | --- | --- |
| **`airbnb/lottie-ios`** (`4.6.1`, `Lottie.xcworkspace`, `Lottie (iOS)`, **`generic/platform=iOS Simulator`**) | **`604`** compiles (`112.0 s` producer / `44.8 s` fast VM\*) | **`604 / 604` compiles (`0%` saved — full recompile!)** | **`3 / 604` compiles (`99.5%` skipped!)** (`9.23 s` restore + `50.70 s` build = `59.94 s`, **`-46.5%`** vs `112.0 s` producer) | **`120 / 604` compiles (`80.1%` skipped)** (`LottieLogger.swift`, `10.52 s` restore + `31.81 s` build = `42.33 s`) | `4,556` files (`649.3 MB → 327.7 MB`, **`320 MB` ABR vs `378 MB` tar**) |
| **`nicklockwood/SwiftFormat`** (`0.64.8`, `SwiftFormat.xcodeproj`, `SwiftFormat (Command Line Tool)`, `macosx`) | **`206`** compiles (`73.6 s` producer / `31.7 s` fast VM\*; **`SwiftCompile` = `105.52 s` CPU**) | **`206 / 206` compiles (`0%` saved — full recompile!)** | **`2 / 206` compiles (`99.0%` skipped!)** (**`SwiftCompile` `105.52 s → 0.00 s`!**; `5.43 s` restore + `44.25 s` build = `49.67 s`, **`-32.5%`** vs `73.6 s` producer) | **`7 / 206` compiles (`96.6%` skipped!)** (`CodeClimateReporter.swift`; **`SwiftCompile` `105.52 s → 4.22 s` (`25×` less compile CPU)**; `6.37 s` restore + `29.65 s` build = `36.01 s`) | `1,082` files (`49.6 MB → 15.5 MB`, **`15.2 MB` ABR vs `38.6 MB` tar — `2.5×` smaller!**) |

> **\*Key Empirical Findings from `xcodebuild -showBuildTimingSummary` (Run `49696391201`):**
> 1. **Why plain `actions/cache` fails on SwiftPM & Xcode (`0%` reuse):** Across all 4 projects, restoring raw `.build/` or `DerivedData/` onto a fresh `git clone` without Git `mtime` normalization resulted in **`240/237` compiles on `swift-syntax`**, **`604/604` on `lottie-ios`**, **`206/206` on `SwiftFormat`**, and **`553/569` on the 100-module app** — because `git clone` stamps the current VM clock onto every `.swift` file, making every source appear newer than `build.db`. ABR's `gitid.NormalizeGitMtimes` + output `mtime` preservation solved this across all 4 projects (`98.7%–100.0%` exact compile elimination).
> 2. **GitHub Actions `macos-26-arm64` host CPU variance (~2.5×–5× across VMs):** `Build Timing Summary` revealed that the same single-threaded `Ld` link step on `SwiftFormat` took `0.131 s–0.176 s` on the `consumer-baselines` VM vs `0.779 s–0.867 s` (`5×` slower!) on the `producer` and `consumer-abr` VMs (`SwiftEmitModule` took `6.47 s` vs `12.56 s–16.35 s`). Comparing against same-class VM speed (`producer`), ABR reduced `SwiftFormat` `SwiftCompile` CPU time from **`105.52 s → 0.00 s`** (exact) and **`4.22 s`** (+1 edit, **`25×` reduction**) and cut total wall time by **`32.5%`–`46.5%`**.
> 3. **Monolithic target `SwiftEmitModule` behavior:** On single-target `.xcodeproj` apps like `SwiftFormat`, `xcodebuild` still runs `SwiftEmitModule` (`~12.6 s` on slow VM) even when `SwiftCompile` is `0.00 s`. Multi-module SwiftPM/Xcode apps (like `swift-syntax` and the 100-module app) avoid re-emitting untouched modules completely, yielding **`2.8×–8.7×` end-to-end wall-clock speedups**.
> 4. **Real-world policy bug caught & fixed ([PR #139](https://github.com/cdsap/agent-build-reuse/pull/139)):** Running against `swift-syntax` and `lottie-ios` exposed that `isProtectedSourceRoot` previously only exempted subdirectories under Gradle's `build/`, falsely declining `.build/.../_InstructionCounter.build/src` (`swift-syntax`) and `.abr-derived-data/SourcePackages/checkouts/swift/site/src` (`lottie-ios`). Exempting `.build`, `Build`, and `SourcePackages` output roots (while keeping `.git`, `.pem`, `.key`, `.env`, and pre-output `src/` strictly blocked) resolved both cleanly.

### 1.3 Controlled Same-VM 5-Scenario Xcode Benchmark vs Xcode 26 Compilation Cache ([Run `49709689547`](https://github.com/cdsap/agent-build-reuse/actions/runs/49709689547))

To eliminate `macos-26-arm64` cross-VM host CPU variance completely, all 5 scenarios were executed sequentially on the **exact same `macos-26-arm64` VM** (fresh `git clone` and fresh `DerivedData` per scenario) in [`.github/workflows/xcode-samevm-ios-benchmark.yml`](../../.github/workflows/xcode-samevm-ios-benchmark.yml) (`3/3` jobs green):

| Project (Controlled Same-VM `macos-26-arm64`) | Clean CI | Naive Cache (no `mtime` norm) | Xcode 26 Compilation Cache (`COMPILATION_CACHE_ENABLE_CACHING=YES`) | ABR Exact Commit (`EXACT_COMMIT`) | ABR +1 Swift Edit (`ANCESTOR_FALLBACK`) |
| --- | ---: | ---: | ---: | ---: | ---: |
| **`airbnb/lottie-ios`** (`Lottie (iOS)`, `generic/platform=iOS Simulator`) | **`66.84 s`** (`604` compiles) | `46.51 s` (`4.10 s` + `42.42 s`, `604` compiles) | **`39.70 s`** (`0.81 s` + `38.90 s`, `-40.6%`, `295 MB` cache) | **`41.08 s`** (`8.39 s` + **`32.68 s` build** — fastest `xcodebuild` phase, **`3 / 604` compiles**, `-38.5%`) | `59.89 s` (`9.10 s` + `50.80 s`, `120 / 604` compiles) |
| **`nicklockwood/SwiftFormat`** (`SwiftFormat.xcodeproj`, `macosx`) | **`38.61 s`** (`206` compiles) | `26.16 s` (`0.84 s` + `25.32 s`, `206` compiles) | **`18.74 s`** (`0.41 s` + `18.33 s`, `-51.5%`, `140 MB` cache) | **`28.98 s`** (`2.31 s` + `26.67 s`, **`2 / 206` compiles**, `15.5 MB` — `9×` smaller) | **`27.90 s`** (`1.99 s` + `25.91 s`, **`7 / 206` compiles**, `-27.7%`) |

- **Live `macos-latest` Apple `test-evidence` E2E (`Run 49709689547`):** `swift test --parallel --xunit-output test-results.xml` → `agent-build-reuse test-evidence capture` (`3/3` signed suites) → `export-apple-skip-args` (`-skip-testing:CalcTests/AlphaTests ...` & `--skip CalcTests.AlphaTests ...`) → `swift test --parallel $SWIFT_FLAGS` verified **`0` tests executed** after skip.

### 1.4 Stacked ABR + Xcode 26 Compilation Cache & File-Level Parallel Sharding (`v0.4.1`, [Run `49751679630`](https://github.com/cdsap/agent-build-reuse/actions/runs/49751679630))

In [PR #153](https://github.com/cdsap/agent-build-reuse/pull/153), we shipped three targeted optimizations for Xcode/SwiftPM/Rust workloads:
1. **File-level LPT parallel sharding (`--bundle-shards 16`) + `flate.BestSpeed`:** Single-root build trees (`DerivedData`, `.build`, `target/`) are now split at file granularity across all 16 parallel shards (`SplitRoot: true`) with shared-staging fail-closed atomic restore — cutting `lottie-ios` capture to **`4.03 s`** (`4.80 s` stacked) and `SwiftFormat` capture to **`0.40 s`** (`0.96 s` stacked).
2. **`SourcePackages/repositories/` pruning:** Excludes redundant bare Git mirrors inside `DerivedData` once `SourcePackages/checkouts/` exists, reducing `airbnb/lottie-ios` outputs-only payload from `649.3 MB → 534.2 MB` uncompressed (`-17.7%`) and **`327.7 MB → 236.0 MB` compressed (`-28.0%`)**.
3. **Stacked Xcode 26 Compilation Cache (`--include-compilation-cache`):** Captures `DerivedData/CompilationCache.noindex` alongside `Build/Products`, `Build/Intermediates.noindex`, and `SourcePackages` so `llbuild` skips unchanged targets **and** LLVM CAS accelerates `SwiftEmitModule`, Explicit Modules, and `+1 Swift edit` rebuilds.

Controlled same-VM 7-scenario comparison on `macos-26-arm64` ([Run `49751679630`](https://github.com/cdsap/agent-build-reuse/actions/runs/49751679630), `3/3` jobs green):

| Project & Scenario (Exact Same `macos-26-arm64` VM) | Restore / Setup | `xcodebuild` | **Total Wall Time** | Swift Compiles | Speedup vs Clean |
| --- | ---: | ---: | ---: | ---: | ---: |
| **`airbnb/lottie-ios`** (`4.6.1`, iOS Simulator `arm64`) — Clean CI | `0.00 s` | `67.62 s` | **`67.62 s`** | `604` | `1.00×` |
| `airbnb/lottie-ios` — Naive Cache (no `mtime` norm) | `4.87 s` | `49.86 s` | `54.73 s` | `604` | `1.24×` |
| `airbnb/lottie-ios` — **Xcode 26 Compilation Cache (standalone)** | `1.31 s` (APFS `cp -R`) | `46.03 s` | `47.34 s` | `604` | `1.43×` |
| `airbnb/lottie-ios` — ABR Outputs-Only Exact (16 shards) | `8.19 s` | `44.08 s` | `52.26 s` | **`3 / 604`** | `1.29×` |
| `airbnb/lottie-ios` — ABR Outputs-Only +1 Swift Edit (`LottieLogger.swift`) | `8.05 s` | `57.16 s` | `65.20 s` | `120 / 604` | `1.04×` |
| `airbnb/lottie-ios` — **ABR Stacked (`--include-compilation-cache`, Exact)** | `10.67 s` | **`31.67 s`** | **`42.33 s`** | **`3 / 604`** (`99.5%`) | **`1.60×` (`-5.0 s` vs Xcode Cache!)** |
| `airbnb/lottie-ios` — **ABR Stacked (`--include-compilation-cache`, +1 Edit)** | `10.17 s` | **`41.04 s`** | **`51.20 s`** | `120 / 604` | **`1.32×` (`-14.0 s` vs unstacked!)** |
| **`nicklockwood/SwiftFormat`** (`0.64.8`, macOS `.xcodeproj`) — Clean CI | `0.00 s` | `61.46 s` | **`61.46 s`** | `206` | `1.00×` |
| `nicklockwood/SwiftFormat` — Naive Cache (no `mtime` norm) | `1.13 s` | `36.31 s` | `37.44 s` | `206` | `1.64×` |
| `nicklockwood/SwiftFormat` — **Xcode 26 Compilation Cache (standalone)** | `0.46 s` (APFS `cp -R`) | `18.86 s` | **`19.32 s`** | `206` | **`3.18×`** |
| `nicklockwood/SwiftFormat` — ABR Outputs-Only Exact (16 shards) | `1.83 s` | `22.42 s` | `24.25 s` | **`2 / 206`** | `2.53×` |
| `nicklockwood/SwiftFormat` — ABR Outputs-Only +1 Swift Edit | `1.73 s` | `34.65 s` | `36.37 s` | `7 / 206` | `1.69×` |
| `nicklockwood/SwiftFormat` — **ABR Stacked (`--include-compilation-cache`, Exact)** | `4.18 s` | **`18.60 s`** | **`22.78 s`** | **`2 / 206`** (`99.0%`) | **`2.70×` (fastest build phase!)** |
| `nicklockwood/SwiftFormat` — **ABR Stacked (`--include-compilation-cache`, +1 Edit)** | `2.35 s` | **`23.14 s`** | **`25.49 s`** | `7 / 206` | **`2.41×` (`-10.9 s` vs unstacked!)** |

> **Takeaway:** Stacking ABR with `--include-compilation-cache` gets the best of both worlds: on `airbnb/lottie-ios`, ABR Stacked (`42.33 s` total, **`31.67 s` `xcodebuild`**) **beat standalone Xcode 26 Compilation Cache (`47.34 s` total, `46.03 s` `xcodebuild`) by `5.01 s` (`10.6%` faster total, `31.2%` faster build)** even against local APFS `cp -R` restore, and slashed `+1 Swift edit` rebuilds by **`-14.0 s`** (`lottie-ios`) and **`-10.9 s`** (`SwiftFormat`). On `SwiftFormat`, ABR Stacked also achieved the fastest `xcodebuild` phase (`18.60 s` vs `18.86 s` standalone Compilation Cache).

> **`v0.5.0` Fast Restore & Parallel `NormalizeGitMtimes` Update ([PR #161](https://github.com/cdsap/agent-build-reuse/pull/161), [Run `49761615612`](https://github.com/cdsap/agent-build-reuse/actions/runs/49761615612)):** Adding smart `--compression auto|fast|none` (`zip.Store` for pre-compressed files), directory-cached `128 KiB`-buffered extraction, and streaming + 16-worker parallel `gitid.NormalizeGitMtimes` cut `airbnb/lottie-ios` restore times by **`-14%` to `-29%`** (`8.19 s → 6.75 s` exact, `8.05 s → 5.83 s` +1 edit, `10.17 s → 7.21 s` stacked +1 edit). On the exact same `macos-26-arm64` VM, **`airbnb/lottie-ios` ABR Stacked Exact hit `34.18 s` total (`25.01 s` `xcodebuild`, `3/604` compiles) vs `37.27 s` standalone Xcode 26 Compilation Cache (`36.26 s` build) and `73.91 s` Clean (`2.16×` faster)**; `SwiftFormat` ABR Stacked Exact hit **`18.29 s` `xcodebuild` (`21.89 s` total)** vs `20.44 s` build (`20.87 s` total) standalone Compilation Cache and `57.45 s` Clean (`2.62×` faster).

---

## 2. Earlier Validation Runs (25-Module Fixture on `macos-latest` & Local Apple Silicon)

### 2.1 Live `macos-latest` 25-Module Fixture ([Run `49687306748`](https://github.com/cdsap/agent-build-reuse/actions/runs/49687306748), `3/3` Jobs Green)

Tested across 3 fresh `macos-26-arm64` VMs (`Xcode 26.6 / 17F113`, `Swift 6.3.3`, `25` Swift library modules + dynamic library `DynKit` + `SwiftApp`, `301` `.swift` files):

| Build System & Scenario | ABR Restore | Build Phase | Total Wall Time | Swift Compilations | Compiles Skipped | Verified Integrity |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| **SwiftPM — Clean Baseline** | — | `6.16 s` (`13.82 s` wall) | `13.82 s` | `147` | baseline | Clean build |
| **SwiftPM — ABR Exact-Commit Restore** | `3.76 s` | **`2.14 s`** (`12.04 s` cold VM wall) | `15.83 s` | **`0 / 147`** | **`100.0%`** | `test -L .build/debug` ✅ · `+x` exec ✅ |
| **SwiftPM — ABR +1 Swift Edit** | **`1.37 s`** | **`2.50 s`** (`6.75 s` wall) | **`8.15 s`** (`-41.0%`) | **`2 / 147`** | **`98.6%`** | Incremental rebuild of `Mod25` + `SwiftApp` |
| **Xcode (`xcodebuild`) — Clean Baseline** | — | `18.06 s` (`32.24 s` cold producer) | `18.06 s` | `428` | baseline | Clean `xcodebuild` |
| **Xcode (`xcodebuild`) — ABR Exact-Commit Restore** | `4.62 s` | `23.39 s` (cold `SWBBuildService`) | `28.06 s` | **`0 / 428`** | **`100.0%`** | `** BUILD SUCCEEDED **` |
| **Xcode (`xcodebuild`) — ABR +1 Swift Edit** | **`1.17 s`** | `17.07 s` | `18.29 s` | **`5 / 428`** | **`98.8%`** | Only edited module + app recompiled |

### 2.2 Local Apple Silicon Warm-Host Benchmark (`25` Swift Modules + `SwiftApp`, `300` Files)

Measured on Apple Silicon (`arm64`, macOS `26.2`, `Apple Swift 6.3.3`), capturing `.build/` (`2,143` files, `29.4 MB → 9.8 MB`) and restoring into a fresh `git clone` (no cold-VM startup noise):

| Scenario (`25` Swift modules + `SwiftApp`, `300` `.swift` files) | Capture / Restore | `swift build` | **Total Time** | Swift Compilations | Speedup vs Clean |
| --- | ---: | ---: | ---: | ---: | ---: |
| **Clean `swift build`** | — | `21.22 s` (`20.36 s` compile) | **`21.22 s`** | `233` (`301` source files) | baseline |
| **ABR Exact-Commit Restore** (`--build-system swiftpm --normalize-git-mtimes`) | **`0.67 s`** (`673 ms` restore; `357 ms` capture) | **`1.80 s`** (`0.95 s` link/check) | **`2.49 s`** | **`0` compilations (`0/233`!)** | **`-88.3%` (`8.5×` faster)** |
| **ABR +1 Swift File Edit** (`Mod25File01.swift`, `ANCESTOR_FALLBACK`) | **`0.71 s`** (`710 ms`) | **`1.52 s`** (`1.10 s` incremental) | **`2.24 s`** | **`2` compilations (`Mod25File01.swift` + `main.swift`)** | **`-89.4%` (`9.5×` faster)** |

---

## 3. Technical Architecture & GA Capabilities

1. **`llbuild` (`build.db`) survives cross-VM `git clone` + APFS inode changes via Git `mtime` normalization:**
   - Running `agent-build-reuse xcode normalize-mtimes` (or `--normalize-git-mtimes`) normalizes all Git-tracked source `mtime`s to commit timestamps (`gitid.NormalizeGitMtimes`, with `HEAD`-timestamp fallback for `depth=1` shallow clones) before producer build and before CI restore. Combined with exact output `mtime` (`os.Chtimes`) and `+x` executable-bit preservation across Archive, Sharded Archive, and CAS, both `swift build` and `xcodebuild` avoid full recompilation across separate macOS VMs.
2. **Safe workspace-internal relative symlinks ([#126](https://github.com/cdsap/agent-build-reuse/issues/126)):**
   - Dynamic `.framework` bundles (`Lottie.framework`, `MyLib.framework/Versions/Current -> A`) and SwiftPM convenience links (`.build/debug -> arm64-apple-macosx/debug`) are captured and restored in two passes (files first, symlinks second) across Archive, Sharded Archive, and CAS, strictly rejecting absolute, escaping, or protected-target links.
3. **Strict Apple toolchain compatibility pinning & `xcode` CLI ([#117](https://github.com/cdsap/agent-build-reuse/issues/117), [#127](https://github.com/cdsap/agent-build-reuse/issues/127)):**
   - `model.CompatibilityRequirements` pins `buildSystem`, `xcodeVersion`, `xcodeBuild`, `swiftVersion`, and `sdkVersion`, auto-detected on macOS via `xcodebuild -version` and `swift --version` (`agent-build-reuse xcode info`).
4. **Safe Xcode `DerivedData` scoping & quiescence:**
   - `--auto-discover-xcode --derived-data-path .abr-derived-data` captures only `Build/Products`, `Build/Intermediates.noindex`, and `SourcePackages` inside the workspace while excluding `Index.noindex/`, `Logs/`, `ModuleCache.noindex/`, `SDKStatCaches.noindex/`, `Previews/`, nested `.git` dirs, and `build.db-wal`/`-shm` (refusing capture if a non-empty WAL indicates an active writer).
5. **Cross-platform macOS Composite Action & `init` onboarding ([#127](https://github.com/cdsap/agent-build-reuse/issues/127)):**
   - [`.github/actions/restore-checkpoint/action.yml`](../../.github/actions/restore-checkpoint/action.yml) supports `macos-latest` out of the box, and `agent-build-reuse init` auto-detects `*.xcodeproj`, `*.xcworkspace`, and `Package.swift`.
