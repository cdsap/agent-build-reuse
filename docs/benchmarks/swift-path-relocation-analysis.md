# SwiftPM and Xcode path-relocation flags

## Measured result

On 2026-12-15, a local Apple Silicon macOS host with Xcode **27.2 (27B52)** and Apple Swift **6.4.2 (swiftlang-6.4.2.1.9)** ran the checked-in one-file Foundation executable through 18 builds. All builds in the controlled run succeeded. All six same-path warm builds kept the original object file. All six relocated builds regenerated it.

| Build system | `-debug-prefix-map` | `SWIFT_ENABLE_EXPLICIT_MODULES` | Cold (s) | Same-path warm (s) | Relocated (s) | Objects changed: warm / relocated |
| --- | --- | --- | ---: | ---: | ---: | --- |
| SwiftPM | off | not set | 4.57 | 0.65 | 2.89 | 0/1 / 1/1 |
| SwiftPM | on | not set | 4.65 | 0.66 | 2.85 | 0/1 / 1/1 |
| Xcode | off | NO | 3.88 | 0.81 | 2.05 | 0/1 / 1/1 |
| Xcode | off | YES | 4.31 | 0.82 | 2.55 | 0/1 / 1/1 |
| Xcode | on | NO | 3.86 | 0.82 | 2.01 | 0/1 / 1/1 |
| Xcode | on | YES | 4.42 | 0.81 | 2.55 | 0/1 / 1/1 |

These are single observations from a tiny fixture, not statistically significant speed comparisons, real-world app benchmarks, or measurements of ABR capture/restore overhead. The observation is object regeneration, measured by modification timestamp, rather than an inferred compiler count from elapsed time. Logs also showed compile commands on relocation. A successful relocated build establishes build success, not preservation of incremental reuse.

## Reproduce

From the repository root on a macOS host with Xcode installed, use a new, disposable output directory inside the worktree:

```bash
python3 -B scripts/swift-path-relocation.py .swift-relocation-run
# Inspect .swift-relocation-run/summary.json and the 18 phase logs.
# Remove .swift-relocation-run after inspecting the results.
```

The script copies [the fixture](../../benchmarks/fixtures/swift-relocation) to a producer path and builds it cold, then warm. It copies sources and `.build`/`.derived` state with `copy2`, preserving file mtimes and symlinks, to a longer consumer path. It removes the producer before the relocated build so stale absolute paths cannot accidentally resolve. There is no source edit between phases. Build state is transferred directly, without ABR, to isolate the build-system behavior.

Prefix mapping is supplied from the current physical workspace root to the same virtual `/abr/source` path on both producer and consumer:

- SwiftPM: `swift build -v -Xswiftc -debug-prefix-map -Xswiftc <workspace>=/abr/source`.
- Xcode: `OTHER_SWIFT_FLAGS=$(inherited) -debug-prefix-map <workspace>=/abr/source`, with separate `SWIFT_ENABLE_EXPLICIT_MODULES=NO` and `YES` cases. It uses Debug, `-Onone`, DWARF, the macOS SDK and signing disabled.

Auxiliary module caches are explicitly local to each workspace and excluded from transfer, as are SwiftPM's auxiliary cache/config/security directories. Other host/toolchain caches are uncontrolled; the table does not claim fully isolated cold SDK compilation. The Xcode project has one Swift source importing Foundation and no external package dependencies. The harness records exit status, wall time, object count and changed-object count, and stops if a cold or warm control fails. A relocated failure is recorded as a result, not silently counted as reuse.

An initial exploratory run also copied the auxiliary `.modules` cache. Both SwiftPM relocated cases failed before package compilation with a `SwiftShims` PCM diagnostic stating that the precompiled file had been compiled with the old module cache path. Excluding that auxiliary cache made both cases succeed, but regenerate their object. That failure is a separate cache-transfer confound, not evidence that SwiftPM cannot build after relocation.

## Interpretation and support boundary

For this fixture and toolchain, debug-prefix mapping did not make native incremental state portable. Enabling explicit modules also did not retain the existing object after relocation. Neither flag is sufficient evidence for removing ABR's workspace compatibility checks. Keep producer and consumer paths aligned when transferring path-sensitive history; retain the documented fail/downgrade behavior for incompatible paths. Do not byte-patch build databases or treat debug-path remapping as a rewrite of build-system dependency keys.

The flags can affect different aspects of compilation; this experiment only tests whether they preserve the fixture's object across a changed workspace path. It does not establish a universal result for every Swift version, Xcode project, module cache configuration, iOS SDK or multi-module dependency graph. The [historical real-world Apple benchmarks](xcode-swiftpm-spike.md) retain their original Xcode 26.6 / Swift 6.3.3 provenance and same-path scope. See also the [Gradle path analysis](path-relocation-analysis.md).
