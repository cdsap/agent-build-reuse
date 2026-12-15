# Xcode & SwiftPM Build Reuse Spike Report

Tracking issues: [#117](https://github.com/cdsap/agent-build-reuse/issues/117) (compat & discovery), [#118](https://github.com/cdsap/agent-build-reuse/issues/118) (`mtime` + exec-bit preservation & Git timestamp normalization), [#119](https://github.com/cdsap/agent-build-reuse/issues/119) (`macos-15` E2E workflow), [#120](https://github.com/cdsap/agent-build-reuse/issues/120) (`init` & report).

## 1. Empirical Apple Silicon Benchmark (`25` Swift Library Modules + `1` App, `300` Swift Files)

Measured on Apple Silicon (`arm64`, macOS `26.2`, `Apple Swift 6.3.3`, `llbuild`-backed `swift build`), capturing `.build/` (`2,143` files, `29.4 MB → 9.8 MB` compressed, `9.4 MB` store footprint) and restoring into a **brand-new `git clone`** at the matching workspace path:

| Scenario (`25` Swift modules + `SwiftApp`, `300` `.swift` files) | Capture / Restore | `swift build` | **Total Time** | Swift Compilations | Speedup vs Clean |
| --- | ---: | ---: | ---: | ---: | ---: |
| **Clean `swift build`** | — | `21.22 s` (`20.36 s` compile) | **`21.22 s`** | `233` (`301` source files) | baseline |
| **ABR Exact-Commit Restore** (`--build-system swiftpm --normalize-git-mtimes`) | **`0.67 s`** (`673 ms` restore; `357 ms` capture) | **`1.80 s`** (`0.95 s` link/check) | **`2.49 s`** | **`0` compilations (`0/233`!)** | **`-88.3%` (`8.5×` faster)** |
| **ABR +1 Swift File Edit** (`Mod25File01.swift`, `ANCESTOR_FALLBACK`) | **`0.71 s`** (`710 ms`) | **`1.52 s`** (`1.10 s` incremental) | **`2.24 s`** | **`2` compilations (`Mod25File01.swift` + `main.swift`)** | **`-89.4%` (`9.5×` faster)** |

- **Binary integrity verified:** The restored `.build/arm64-apple-macosx/debug/SwiftApp` executable retained `+x` (`0o755`) permissions and executed cleanly (`ABR_SWIFT_RESULT=-8224635116911141395`).
- **GitHub Actions `macos-15` E2E workflow:** [`.github/workflows/xcode-swiftpm-spike.yml`](../../.github/workflows/xcode-swiftpm-spike.yml) runs both `swift build` and `xcodebuild -scheme SwiftApp -destination 'platform=macOS' -derivedDataPath ... build` across separate fresh `macos-15` VMs ([Run `49577712985`](https://github.com/cdsap/agent-build-reuse/actions/runs/49577712985)).

---

## 2. Key Technical Findings (`llbuild`, `mtime`, and `DerivedData`)

1. **`llbuild` (`build.db`) survives fresh `git clone` + cross-machine APFS inode changes when `mtime`s are normalized:**
   - Unlike Gradle (which content-hashes source files via `fileHashes.bin`), SwiftPM and Xcode's `llbuild` (`build.db`) compare `(path, size, mtime)`.
   - Normalizing tracked Git source `mtime`s to commit timestamps (`gitid.NormalizeGitMtimes`, `303` files normalized in milliseconds, with `HEAD`-timestamp fallback for `depth=1` shallow clones) **before** producer build and **before** consumer restore, combined with preserving exact output `mtime`s (`os.Chtimes`) and `+x` executable bits across Archive, Sharded Archive, and CAS, produced **`0` Swift recompilations** on exact commit and **only `2` compilations** (`Mod25File01.swift` + `main.swift`) on a 1-file PR edit.
2. **Strict Apple toolchain compatibility pinning:**
   - Extended `model.CompatibilityRequirements` (schema-v1 backwards-compatible `omitempty`) with `buildSystem`, `xcodeVersion`, `xcodeBuild`, `swiftVersion`, and `sdkVersion`, auto-detected on macOS via `xcodebuild -version` and `swift --version`.
   - Mismatched Xcode build numbers (e.g. `16C5032a` vs `16D100`) or Swift versions fail open before download (`INCOMPATIBLE_XCODE_BUILD` / `INCOMPATIBLE_SWIFT_VERSION`).
3. **Safe Xcode `DerivedData` scoping & quiescence:**
   - `--auto-discover-xcode --derived-data-path .abr-derived-data` captures only `Build/Products`, `Build/Intermediates.noindex`, and `SourcePackages` inside the workspace while automatically excluding `Index.noindex/`, `Logs/`, `ModuleCache.noindex/`, `SDKStatCaches.noindex/`, `Previews/`, nested `.git` dirs, and `build.db-wal`/`-shm`.
   - `CheckXcodeQuiescence` refuses capture if a non-empty `build.db-wal` SQLite WAL file indicates an active `xcodebuild`/`SWBBuildService`/`swift-build` writer.

---

## 3. Verdict & Remaining Work for Full iOS/Xcode GA

**Verdict: STRONG GO.** SwiftPM (`llbuild`) build reuse works cleanly right now with **`8.5×–9.5×` speedups** (`0` exact recompilations, `2` incremental recompilations) and `agent-build-reuse init` now auto-detects `Package.swift` and `*.xcodeproj`/`*.xcworkspace` to generate `macos-15` workflows.

Two focused follow-ups before declaring full iOS `.xcodeproj` GA:
1. **Safe workspace-internal relative symlinks:** Dynamic `.framework` bundles (`MyLib.framework/Versions/Current -> A`) and `.build/debug -> arm64-apple-macosx/debug` rely on relative symlinks. Archive/CAS currently skips all symlinks for security; allowing strictly workspace-internal relative symlinks (validating target stays inside the owned root) will unlock dynamic frameworks.
2. **Code-signing separation on iOS device builds:** Simulator builds (`-destination 'generic/platform=iOS Simulator'` or `CODE_SIGNING_ALLOWED=NO`) work identically to macOS builds; signed IPA/device builds will naturally re-run only the final `CodeSign` phase on CI (mirroring `:app:packageDemoDebug` on Android `nowinandroid`).
