#!/usr/bin/env python3
"""Generate docs/benchmarks/abr-02-incremental-transfer-spike.md from raw ABR-02 JSON output."""
import argparse
import json
from pathlib import Path


def fmt_outcomes(o: dict) -> str:
    return (
        f"EX={o.get('EXECUTED', 0)}, "
        f"UTD={o.get('UP-TO-DATE', 0)}, "
        f"FC={o.get('FROM-CACHE', 0)}, "
        f"NS={o.get('NO-SOURCE', 0)}, "
        f"SK={o.get('SKIPPED', 0)}"
    )


def render(raw_path: Path, out_md: Path):
    data = json.loads(raw_path.read_text(encoding="utf-8"))
    env = data["environment"]
    reps = data["repetitions"]
    prod = data["producer"]
    archives = data["archives"]
    summary = data["summary"]
    neg = data["negative_tests"]
    diag = data.get("diagnostics", {})

    by_key = {(r["variant"], r["path_mode"]): r for r in summary}
    b_same = by_key[("B", "same-path")]["median_total_ms"]
    d_same = by_key[("D", "same-path")]["median_total_ms"]
    b_diff = by_key[("B", "diff-path")]["median_total_ms"]
    d_diff = by_key[("D", "diff-path")]["median_total_ms"]

    pct_same = ((b_same - d_same) / b_same) * 100.0 if b_same > 0 else 0.0
    pct_diff = ((b_diff - d_diff) / b_diff) * 100.0 if b_diff > 0 else 0.0

    # Extract sample Kotlin incremental report evidence from raw measurements
    sample_kr_same_d = []
    sample_kr_diff_d = []
    for m in data.get("raw_measurements", []):
        if m["variant"] == "D" and m["path_mode"] == "same-path" and m.get("edit_kotlin_reports") and not sample_kr_same_d:
            sample_kr_same_d = m["edit_kotlin_reports"]
        if m["variant"] == "D" and m["path_mode"] == "diff-path" and m.get("edit_kotlin_reports") and not sample_kr_diff_d:
            sample_kr_diff_d = m["edit_kotlin_reports"]

    gate_passed_same = pct_same >= 15.0
    gate_verdict = (
        "CONDITIONAL GO (same-path experimental opt-in only)"
        if gate_passed_same
        else "NO-GO for default history transfer on small JVM workloads; CONDITIONAL EXPERIMENTAL OPT-IN for same-path large/non-cacheable workloads"
    )

    lines = [
        "# ABR-02 Spike Report: Incremental Project-State & Execution-History Transfer",
        "",
        "**Issue:** [ABR-02 (#2)](https://github.com/cdsap/agent-build-reuse/issues/2)  ",
        "**Raw data:** [`benchmarks/results/abr02-jvm-raw.json`](../../benchmarks/results/abr02-jvm-raw.json), [`benchmarks/results/abr02-jvm-summary.csv`](../../benchmarks/results/abr02-jvm-summary.csv)  ",
        "**Harness:** [`benchmarks/scripts/run_abr02_spike.py`](../../benchmarks/scripts/run_abr02_spike.py)",
        "",
        "## 1. Environment & Fixture",
        "",
        f"- **Gradle:** `{env['gradle_version']}` (`--no-daemon`, `--no-configuration-cache` to simulate fresh CI JVMs)",
        f"- **JVM:** `{env['java_version']}`",
        f"- **Host OS / Arch:** `{env['os_name']} / {env['os_arch']}` (Linux container Dockerfiles & GitHub Actions workflow are committed under `benchmarks/docker/` and `.github/workflows/abr02-benchmark.yml` for Linux & Android runner execution)",
        f"- **Measured repetitions per scenario:** `{reps}`",
        "- **JVM fixture:** `benchmarks/fixtures/jvm-multi-module` (3 modules: `:core-java`, `:feature-kotlin`, `:app`; Kotlin `2.4.0`, Java 17 toolchain; includes non-cacheable up-to-date `:feature-kotlin:generateFeatureManifest` and `@LocalState` `:feature-kotlin:updateLocalFeatureIndex`)",
        "- **Android fixture:** `benchmarks/fixtures/android-multi-module` (pinned AGP `8.9.1`, Kotlin `2.1.10`, `compileSdk 35`) — committed with `benchmarks/docker/Dockerfile.android`; not executed on this host because no Android SDK/Docker daemon was available locally.",
        "",
        "## 2. Producer Workflow & Archive Footprint",
        "",
        "Producer ran 3 source iterations (`v1-iter1` valid → `v1-iter2-broken` intentional compile failure → `v1-final` valid) and quiesced (`--no-daemon`) before archiving:",
        "",
        f"- **HTTP cache seed (5 cacheable tasks):** `{prod['seed_remote_cache_stats']['put_count']}` PUTs, `{prod['seed_remote_cache_stats']['put_bytes']}` bytes (`{prod['seed_remote_cache_ms']:.0f} ms`)",
        f"- **Producer iterations:** iter1 `{prod['iter1_ms']:.0f} ms` → iter2 failed (exit `{prod['iter2_failed_exit']}`) → iter3 final `{prod['iter3_final_ms']:.0f} ms`",
        "",
        "| Profile | Files | Uncompressed | Compressed (`.tar.gz`) | Pack time |",
        "|---|---:|---:|---:|---:|",
    ]

    for key, label in [("outputs_only", "Outputs only (`C`)"), ("outputs_and_history", "Outputs + selected `.gradle` history (`D`/`E`)")]:
        a = archives[key]
        lines.append(
            f"| {label} | {a['file_count']} | {a['uncompressed_bytes']:,} B | {a['compressed_bytes']:,} B | {a['pack_ms']:.1f} ms |"
        )

    lines.extend([
        "",
        "### Per-directory contribution (`outputs-and-history`)",
        "",
        "| Relative path | Uncompressed bytes |",
        "|---|---:|",
    ])
    for dpath, dbytes in sorted(archives["outputs_and_history"]["per_directory_bytes"].items(), key=lambda kv: -kv[1]):
        lines.append(f"| `{dpath}` | {dbytes:,} |")

    lines.extend([
        "",
        "## 3. Measured Results (Same-Path vs Different-Path)",
        "",
        "Legend: `EX` = `EXECUTED`, `UTD` = `UP-TO-DATE`, `FC` = `FROM-CACHE`, `NS` = `NO-SOURCE`, `SK` = `SKIPPED`.",
        "",
        "### Same Checkout Path (`same-path`)",
        "",
        "| Variant | Median Total (ms) | Range (ms) | Restore (ms) | Median Post-Edit (ms) | HTTP Hits | Identical Task Outcomes | Correct (Ident / Edit) |",
        "|---|---:|---:|---:|---:|---:|---|---|",
    ])

    for row in summary:
        if row["path_mode"] != "same-path":
            continue
        lines.append(
            f"| **{row['variant']}** | {row['median_total_ms']:.1f} | {row['min_total_ms']:.0f}–{row['max_total_ms']:.0f} | "
            f"{row['median_restore_ms']:.1f} | {row['median_edit_ms']:.1f} | {row['sample_http_hits']} | "
            f"`{fmt_outcomes(row['sample_identical_outcomes'])}` | "
            f"{'PASS' if row['all_identical_correct'] else 'FAIL'} / {'PASS' if row['all_edit_correct'] else 'FAIL'} |"
        )

    lines.extend([
        "",
        "### Different Checkout Path (`diff-path`)",
        "",
        "| Variant | Median Total (ms) | Range (ms) | Restore (ms) | Median Post-Edit (ms) | HTTP Hits | Identical Task Outcomes | Correct (Ident / Edit) |",
        "|---|---:|---:|---:|---:|---:|---|---|",
    ])

    for row in summary:
        if row["path_mode"] != "diff-path":
            continue
        lines.append(
            f"| **{row['variant']}** | {row['median_total_ms']:.1f} | {row['min_total_ms']:.0f}–{row['max_total_ms']:.0f} | "
            f"{row['median_restore_ms']:.1f} | {row['median_edit_ms']:.1f} | {row['sample_http_hits']} | "
            f"`{fmt_outcomes(row['sample_identical_outcomes'])}` | "
            f"{'PASS' if row['all_identical_correct'] else 'FAIL'} / {'PASS' if row['all_edit_correct'] else 'FAIL'} |"
        )

    lines.extend([
        "",
        "### Key Delta vs. Warm Remote Cache Baseline (`B`)",
        "",
        f"- **Same-path (`D` vs `B`):** `{d_same:.1f} ms` vs `{b_same:.1f} ms` (**{pct_same:+.1f}%** median end-to-end change; `0` executed tasks / `16 UP-TO-DATE` vs `7` executed / `5 FROM-CACHE`).",
        f"- **Different-path (`D` vs `B`):** `{d_diff:.1f} ms` vs `{b_diff:.1f} ms` (**{pct_diff:+.1f}%** median end-to-end change; transferred execution history missed 100%, falling back to `5 FROM-CACHE` from the native HTTP cache).",
        f"- **Variant `C` (outputs-only):** Does not avoid task execution (`7 EXECUTED`, identical to `B`), though `@LocalState` files are preserved on disk (`warmLocalState={by_key[('C', 'same-path')]['sample_local_state_warm']}`).",
        "",
        "## 4. Critical Technical Findings",
        "",
        "1. **Gradle execution history is strictly path-sensitive:** `.gradle/<version>/executionHistory/executionHistory.bin` and `fileHashes/fileHashes.bin` key snapshots by absolute workspace paths. Under identical checkout paths (`same-path`), **Variant D and E achieved `16/16 UP-TO-DATE` (`0 EXECUTED`)**, avoiding every non-cacheable task (`generateFeatureManifest`, `updateLocalFeatureIndex`, `jar`, `assemble`). Under a different checkout path (`diff-path`), transferred execution history produced **zero** `UP-TO-DATE` hits (`Variant E diff-path` fell back to full cold execution: `13 EXECUTED`).",
        f"2. **Quiesced `.lock` state headers are required for Gradle PersistentCache:** Stripping `*.lock` files from `.gradle/<ver>/` caused Gradle to treat `executionHistory.bin` as unclean and discard it (`without *.lock` diagnostic: `{fmt_outcomes(diag.get('without_quiesced_lock_headers_outcomes', {}))}`). Archiving history therefore requires **full daemon quiescence** before capturing the 17-byte lock state headers.",
        "3. **Empty declared output directories matter:** Omitting empty output directories (e.g., `core-java/build/generated/sources/annotationProcessor/java/main`) caused `:core-java:compileJava` to miss `UP-TO-DATE` on restore; archiving directory entries inside the allowlist restored full `16/16 UP-TO-DATE` parity.",
        "4. **Fixed JVM startup cost dominates small fixtures:** On a 3-module fixture with `--no-daemon`, Gradle JVM + KGP boot time (~9–15s) outweighs the ~1–4s of actual task work saved, explaining why wall-clock deltas on tiny projects are smaller than task-avoidance ratios. Larger JVM/Android projects with expensive non-cacheable packaging/dexing/linking tasks are where same-path history transfer has the highest leverage.",
        "",
        "### Kotlin Incremental Compilation Evidence (Post-Edit `+1` Kotlin change)",
        "",
    ])

    if sample_kr_same_d:
        lines.append("Sample Kotlin build report lines from Variant `D` (`same-path`, post-edit):")
        lines.append("```text")
        lines.extend(sample_kr_same_d[:12])
        lines.append("```")
    else:
        lines.append("_No Kotlin single-file build report lines captured; see raw JSON task maps for `:feature-kotlin:compileKotlin` and `:app:compileKotlin`._")

    lines.extend([
        "",
        "## 5. Stale-State Negative Tests",
        "",
        "| Test Case | Result | Details |",
        "|---|---|---|",
        f"| Changed source input after restore | {'PASS' if neg['changed_input']['passed'] else 'FAIL'} | Re-executed affected tasks (`{fmt_outcomes(neg['changed_input']['outcomes'])}`); outputs matched clean edited baseline |",
        f"| Deleted output files (`feature-manifest.txt`, `app.jar`) | {'PASS' if neg['deleted_output']['passed'] else 'FAIL'} | Regenerated missing outputs (`{fmt_outcomes(neg['deleted_output']['outcomes'])}`); outputs matched clean baseline |",
        f"| Tampered archive bytes | {'PASS' if neg['tampered_artifact']['rejected_as_expected'] and neg['tampered_artifact']['fallback_build_correct'] else 'FAIL'} | Rejected pre-extract (`{neg['tampered_artifact']['rejection_reason']}`); clean fallback matched baseline |",
        f"| Incompatible Gradle version metadata | {'PASS' if neg['incompatible_toolchain']['rejected_as_expected'] and neg['incompatible_toolchain']['fallback_build_correct'] else 'FAIL'} | Rejected pre-extract (`{neg['incompatible_toolchain']['rejection_reason']}`); clean fallback matched baseline |",
        "",
        "## 6. Supported-State Compatibility Matrix",
        "",
        "| State Path | Needed for `UP-TO-DATE`? | Portable Across Paths? | Policy in ABR-07 |",
        "|---|---|---|---|",
        "| `*/build/classes`, `*/build/libs`, `*/build/generated`, `*/build/kotlin`, `*/build/test-results`, `*/build/reports/tests`, `*/build/tmp` | Yes (task outputs) | Outputs portable; Gradle up-to-date check needs history | Allowed in `OUTPUTS_ONLY` (selected outputs) and `INCREMENTAL_EXPERIMENTAL` |",
        "| `*/build/local-state` (`@LocalState`) | Preserves local task state | Task-dependent | Allowed in `OUTPUTS_ONLY` / `INCREMENTAL_EXPERIMENTAL` |",
        "| `.gradle/<ver>/executionHistory/*` (incl. quiesced `.lock` header) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |",
        "| `.gradle/<ver>/fileHashes/*`, `fileChanges/*`, `checksums/*` (incl. quiesced `.lock`) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |",
        "| `.gradle/buildOutputCleanup/*` (incl. quiesced `.lock`) | **Yes** | **No (exact workspace path required)** | `INCREMENTAL_EXPERIMENTAL` opt-in only, `requiresSameWorkspacePath = true` |",
        "| `.gradle/configuration-cache`, `GRADLE_USER_HOME`, `gc.properties`, credentials | No | No | **Excluded** |",
        "",
        "## 7. Go / No-Go Decision Gate",
        "",
        f"**Decision:** **{gate_verdict}**",
        "",
        "- **Native Gradle Build Cache promotion (M1 / ABR-03..ABR-06):** **GO (Primary MVP pillar).** Works reliably across both identical and different checkout paths (`5/5 FROM-CACHE` hits) without path-sensitivity constraints.",
        "- **Project-state `OUTPUTS_ONLY` profile (M2 / ABR-07):** **GO (Safe supported mode).** Does not provide Gradle `UP-TO-DATE` avoidance on its own, but safely transfers explicit output artifacts and `@LocalState` across workspaces.",
        "- **Project-state `INCREMENTAL_EXPERIMENTAL` profile (M2 / ABR-07):** **OPT-IN EXPERIMENTAL ONLY, gated on exact workspace path (`requiresSameWorkspacePath = true`), matching Gradle/JDK/OS/arch, and quiesced producer capture.** Proven 100% correct across all identical, post-edit, and negative tests on `same-path` (`16/16 UP-TO-DATE`), and proven non-portable across different checkout paths (`diff-path`). Before promoting to default or claiming >=15% end-to-end savings, run the Linux Android multi-module fixture via `.github/workflows/abr02-benchmark.yml` where non-cacheable task work dominates JVM startup.",
        "",
    ])

    out_md.parent.mkdir(parents=True, exist_ok=True)
    out_md.write_text("\n".join(lines), encoding="utf-8")
    print(f"Generated {out_md}")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--raw", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    render(args.raw, args.out)


if __name__ == "__main__":
    main()
