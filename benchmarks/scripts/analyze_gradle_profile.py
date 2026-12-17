#!/usr/bin/env python3
"""Analyze Gradle 9.7.1 BuildOperation JSON + JDK Flight Recorder (.jfr) profiles."""

import argparse
import json
import pathlib
import subprocess
import sys
from collections import Counter


def parse_jfr(jfr_path: pathlib.Path) -> dict:
    if not jfr_path or not jfr_path.exists():
        return {"error": "jfr file missing", "totalSamples": 0}
    cmd = ["jfr", "print", "--events", "jdk.ExecutionSample,jdk.NativeMethodSample", "--json", str(jfr_path)]
    proc = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if proc.returncode != 0:
        return {"error": proc.stderr.strip(), "totalSamples": 0}
    data = json.loads(proc.stdout)
    events = data.get("recording", {}).get("events", [])
    total = len(events)
    java_samples = sum(1 for e in events if e.get("type") == "jdk.ExecutionSample")
    native_samples = sum(1 for e in events if e.get("type") == "jdk.NativeMethodSample")

    # Categorize each execution sample using top-down priority across its stack trace.
    # Also compute inclusive counts (any frame in stack matches category) so overlapping
    # work (e.g. BuildCacheStep calling Snapshotter) is completely transparent.
    categories = [
        ("execution_history", [
            "org.gradle.internal.execution.history.",
            "LoadPreviousExecutionStateStep",
            "StoreExecutionStateStep",
            "SkipUpToDateStep",
            "DefaultExecutionStateChangeDetector",
            "org.gradle.cache.internal.btree.",
            "DefaultFileHashes",
        ]),
        ("cache_unpack_io", [
            "org.gradle.caching.",
            "BuildCacheStep",
            "TarBuildCacheEntryPacker",
            "GZipBuildCacheEntryPacker",
            "DirectoryBuildCacheService",
            "org.apache.commons.compress.archivers.tar.",
            "java.util.zip.GZIPInputStream",
            "java.util.zip.Inflater",
        ]),
        ("snapshotting_hashing", [
            "org.gradle.internal.snapshot.",
            "org.gradle.internal.fingerprint.",
            "org.gradle.internal.vfs.",
            "org.gradle.internal.hash.",
            "SnapshotTaskInputs",
            "CaptureMutableStateBeforeExecutionStep",
            "CaptureOutputsBeforeExecutionStep",
            "CaptureOutputsAfterExecutionStep",
            "CaptureIncrementalStateBeforeExecutionStep",
            "IdentifyStep",
            "RecordOutputsStep",
            "FileSystemSnapshotter",
            "DefaultFileHasher",
        ]),
        ("task_execution", [
            "org.gradle.internal.execution.steps.ExecuteStep",
            "ExecuteTaskAction",
            "com.android.build.",
            "com.android.tools.",
            "org.jetbrains.kotlin.",
            "com.google.devtools.ksp.",
            "com.google.protobuf.",
            "dagger.",
        ]),
        ("config_cache_and_config", [
            "org.gradle.internal.cc.",
            "org.gradle.configurationcache.",
            "org.gradle.configuration.",
            "org.gradle.groovy.",
            "org.gradle.kotlin.dsl.",
        ]),
    ]

    inclusive = Counter()
    exclusive_primary = Counter()
    step_inclusive = Counter()
    top_methods = Counter()

    step_markers = [
        "IdentifyStep",
        "LoadPreviousExecutionStateStep",
        "SkipUpToDateStep",
        "DefaultExecutionStateChangeDetector",
        "BuildCacheStep",
        "TarBuildCacheEntryPacker",
        "CaptureMutableStateBeforeExecutionStep",
        "CaptureOutputsBeforeExecutionStep",
        "CaptureOutputsAfterExecutionStep",
        "CaptureIncrementalStateBeforeExecutionStep",
        "StoreExecutionStateStep",
        "ExecuteStep",
        "DefaultFileSystemSnapshotter",
        "BTreePersistentIndexedCache",
    ]

    for ev in events:
        st = ev.get("values", {}).get("stackTrace") or {}
        frames = st.get("frames") or []
        names = []
        for fr in frames:
            m = fr.get("method") or {}
            cls = (m.get("type") or {}).get("name", "")
            mname = m.get("name", "")
            full = f"{cls}.{mname}"
            names.append(full)
        if names:
            top_methods[names[0]] += 1
        joined = "\n".join(names)

        matched = []
        for cat, pats in categories:
            if any(p in joined for p in pats):
                inclusive[cat] += 1
                matched.append(cat)

        for sm in step_markers:
            if sm in joined:
                step_inclusive[sm] += 1

        # Pick most specific primary bucket (walk stack leaf-to-root so actual active work wins)
        primary = "other_gradle_jvm"
        for frame_name in names:
            found = None
            for cat, pats in categories:
                if any(p in frame_name for p in pats):
                    found = cat
                    break
            if found:
                primary = found
                break
        exclusive_primary[primary] += 1

    def pct(n: int) -> float:
        return round((n / total) * 100.0, 2) if total > 0 else 0.0

    return {
        "totalSamples": total,
        "javaSamples": java_samples,
        "nativeSamples": native_samples,
        "primarySamples": {k: {"samples": v, "pct": pct(v)} for k, v in exclusive_primary.most_common()},
        "inclusiveSamples": {k: {"samples": v, "pct": pct(v)} for k, v in inclusive.most_common()},
        "stepSamples": {k: {"samples": v, "pct": pct(v)} for k, v in step_inclusive.most_common()},
        "topLeafMethods": [{"method": k, "samples": v, "pct": pct(v)} for k, v in top_methods.most_common(15)],
    }


def summarize_ops(ops_data: dict) -> dict:
    ops = ops_data.get("operations", {})

    def sum_matching(substrs):
        c, s, mx = 0, 0, 0
        matched = {}
        for k, v in ops.items():
            if any(sub in k for sub in substrs):
                c += v["count"]
                s += v["sumMs"]
                mx = max(mx, v["maxMs"])
                matched[k] = v
        return {"count": c, "sumMs": s, "maxMs": mx, "matched": matched}

    exec_task = sum_matching(["ExecuteTaskBuildOperationType"])
    exec_action = sum_matching(["ExecuteTaskActionBuildOperationType"])
    snap_inputs = sum_matching(["SnapshotTaskInputsBuildOperationType"])
    snap_mutable_before = sum_matching(["CaptureMutableStateBeforeExecutionStep", "CaptureOutputsBeforeExecutionStep"])
    snap_outputs_after = sum_matching(["SnapshotTaskOutputs", "SnapshotOutputs", "CaptureOutputsAfterExecutionStep"])
    local_load = sum_matching(["BuildCacheLocalLoadBuildOperationType"])
    remote_load = sum_matching(["BuildCacheRemoteLoadBuildOperationType"])
    unpack = sum_matching(["BuildCacheArchiveUnpackBuildOperationType"])
    pack = sum_matching(["BuildCacheArchivePackBuildOperationType"])
    local_store = sum_matching(["BuildCacheLocalStoreBuildOperationType"])
    cc_load = sum_matching(["ConfigurationCacheLoadBuildOperationType"])
    cc_store = sum_matching(["ConfigurationCacheStoreBuildOperationType"])
    configure = sum_matching(["ConfigureBuildBuildOperationType"])
    run_work = sum_matching(["RunRequestedWorkBuildOperationType"])
    run_build = sum_matching(["RunBuildBuildOperationType"])

    # Note: In Gradle 9.7.1, CaptureMutableStateBeforeExecutionStep nests inside
    # SnapshotTaskInputsBuildOperationType, and BuildCacheArchiveUnpackBuildOperationType
    # nests inside BuildCacheLocalLoadBuildOperationType (and ArchivePack inside LocalStore).
    accounted_in_task = (
        exec_action["sumMs"]
        + snap_inputs["sumMs"]
        + snap_outputs_after["sumMs"]
        + local_load["sumMs"]
        + remote_load["sumMs"]
        + local_store["sumMs"]
    )
    residual_task_overhead = max(0, exec_task["sumMs"] - accounted_in_task)

    return {
        "gradleVersion": ops_data.get("gradleVersion", ""),
        "runBuildMs": run_build["sumMs"],
        "runRequestedWorkMs": run_work["sumMs"],
        "taskOutcomes": ops_data.get("taskOutcomes", {}),
        "cacheMetrics": ops_data.get("cacheMetrics", {}),
        "aggregatesMs": {
            "executeTaskTotal": exec_task["sumMs"],
            "executeTaskAction": exec_action["sumMs"],
            "snapshotTaskInputs": snap_inputs["sumMs"],
            "snapshotTaskInputsCount": snap_inputs["count"],
            "captureMutableBefore": snap_mutable_before["sumMs"],
            "captureMutableBeforeCount": snap_mutable_before["count"],
            "snapshotTaskOutputs": snap_outputs_after["sumMs"],
            "buildCacheLocalLoad": local_load["sumMs"],
            "buildCacheLocalLoadCount": local_load["count"],
            "buildCacheArchiveUnpack": unpack["sumMs"],
            "buildCacheArchiveUnpackCount": unpack["count"],
            "buildCacheArchivePack": pack["sumMs"],
            "buildCacheLocalStore": local_store["sumMs"],
            "residualTaskEngineOverhead": residual_task_overhead,
            "configCacheLoad": cc_load["sumMs"],
            "configCacheStore": cc_store["sumMs"],
            "configureBuild": configure["sumMs"],
        },
        "slowestTasks": ops_data.get("slowestTasks", [])[:15],
        "allOperationsTop25": [
            {"op": k, **v}
            for k, v in sorted(ops.items(), key=lambda kv: kv[1]["sumMs"], reverse=True)[:25]
        ],
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--scenario", action="append", required=True,
                    help="name:wall_ms:ops_json:jfr_file")
    ap.add_argument("--out-json", required=True)
    ap.add_argument("--out-md", required=True)
    args = ap.parse_args()

    results = []
    for item in args.scenario:
        name, wall_ms_str, ops_path, jfr_path = item.split(":", 3)
        ops_raw = json.loads(pathlib.Path(ops_path).read_text()) if pathlib.Path(ops_path).exists() else {}
        ops_sum = summarize_ops(ops_raw)
        jfr_sum = parse_jfr(pathlib.Path(jfr_path)) if jfr_path else {}
        results.append({
            "name": name,
            "wallMs": int(wall_ms_str),
            "buildOps": ops_sum,
            "jfr": jfr_sum,
        })

    pathlib.Path(args.out_json).write_text(json.dumps(results, indent=2))

    # Render clean Markdown summary
    lines = [
        "## Gradle 9.7.1 Internal Operation & JFR Profiling (`android/nowinandroid`)",
        "",
        "### 1. Aggregate BuildOperation Timings (Sum Across All Workers & 551 Tasks)",
        "",
        "| Metric | " + " | ".join(r["name"] for r in results) + " |",
        "| --- | " + " | ".join("---:" for _ in results) + " |",
    ]

    def row(label, fn):
        lines.append("| " + label + " | " + " | ".join(fn(r) for r in results) + " |")

    row("**Wall-clock CLI duration**", lambda r: f"**{r['wallMs']/1000:.2f} s**")
    row("`RunBuild` (daemon wall)", lambda r: f"{r['buildOps']['runBuildMs']/1000:.2f} s")
    row("`ConfigureBuild` (config phase wall)", lambda r: f"{r['buildOps']['aggregatesMs']['configureBuild']/1000:.2f} s")
    row("`RunRequestedWork` (execution phase wall)", lambda r: f"**{r['buildOps'].get('runRequestedWorkMs',0)/1000:.2f} s**")
    row("`ExecuteTask` aggregate sum (all workers)", lambda r: f"{r['buildOps']['aggregatesMs']['executeTaskTotal']} ms")
    row("↳ `SnapshotTaskInputs` (count / sum)", lambda r: f"{r['buildOps']['aggregatesMs']['snapshotTaskInputsCount']} / **{r['buildOps']['aggregatesMs']['snapshotTaskInputs']} ms**")
    row("↳ `CaptureMutableStateBeforeExecution` (count / sum)", lambda r: f"{r['buildOps']['aggregatesMs']['captureMutableBeforeCount']} / **{r['buildOps']['aggregatesMs']['captureMutableBefore']} ms**")
    row("↳ `BuildCacheLocalLoad` (hits / sum)", lambda r: f"{r['buildOps']['cacheMetrics'].get('localHits',0)} / **{r['buildOps']['aggregatesMs']['buildCacheLocalLoad']} ms**")
    row("↳ `BuildCacheArchiveUnpack` (entries / MB / sum)", lambda r: f"{r['buildOps']['cacheMetrics'].get('unpackEntryCount',0)} / {r['buildOps']['cacheMetrics'].get('unpackArchiveBytes',0)/1048576:.1f} MB / **{r['buildOps']['aggregatesMs']['buildCacheArchiveUnpack']} ms**")
    row("↳ `BuildCacheArchivePack` + `LocalStore`", lambda r: f"{r['buildOps']['aggregatesMs']['buildCacheArchivePack'] + r['buildOps']['aggregatesMs']['buildCacheLocalStore']} ms")
    row("↳ `ExecuteTaskAction` (actual task code)", lambda r: f"**{r['buildOps']['aggregatesMs']['executeTaskAction']} ms**")
    row("↳ Residual task-engine overhead (history load/diff/store, output snap)", lambda r: f"**{r['buildOps']['aggregatesMs']['residualTaskEngineOverhead']} ms**")
    row("`ConfigurationCache` load / store", lambda r: f"{r['buildOps']['aggregatesMs']['configCacheLoad']} ms / {r['buildOps']['aggregatesMs']['configCacheStore']} ms")

    lines += [
        "",
        "### 2. Task Outcomes (Count / Aggregate Task Time)",
        "",
        "| Outcome | " + " | ".join(r["name"] for r in results) + " |",
        "| --- | " + " | ".join("---:" for _ in results) + " |",
    ]
    for outcome in ["UP-TO-DATE", "FROM-CACHE", "EXECUTED", "NO-SOURCE", "SKIPPED"]:
        row(f"`{outcome}`", lambda r, o=outcome: (
            f"{r['buildOps']['taskOutcomes'].get(o, {}).get('count', 0)} "
            f"({r['buildOps']['taskOutcomes'].get(o, {}).get('sumMs', 0)} ms)"
        ))

    lines += [
        "",
        "### 3. JDK Flight Recorder (`jdk.ExecutionSample`) CPU Attribution",
        "",
        "| Subsystem (Inclusive % / Leaf-Primary %) | " + " | ".join(r["name"] for r in results) + " |",
        "| --- | " + " | ".join("---:" for _ in results) + " |",
    ]
    row("Total JFR samples (Java + Native)", lambda r: f"{r['jfr'].get('totalSamples', 0)} ({r['jfr'].get('javaSamples',0)} Java + {r['jfr'].get('nativeSamples',0)} Native)")
    for cat, label in [
        ("snapshotting_hashing", "Snapshotting, Fingerprinting & VFS Hashing"),
        ("cache_unpack_io", "Build Cache Lookup & Tar/Gzip Unpacking"),
        ("execution_history", "Execution History (`executionHistory.bin` / `fileHashes.bin` / BTree / UP-TO-DATE diff)"),
        ("task_execution", "Task Execution (AGP / Kotlin / DEX / AAPT2)"),
        ("config_cache_and_config", "Configuration & Configuration Cache"),
    ]:
        row(label, lambda r, c=cat: (
            f"{r['jfr'].get('inclusiveSamples', {}).get(c, {}).get('pct', 0)}% incl "
            f"({r['jfr'].get('inclusiveSamples', {}).get(c, {}).get('samples', 0)}) / "
            f"{r['jfr'].get('primarySamples', {}).get(c, {}).get('pct', 0)}% leaf"
        ))

    lines += [
        "",
        "### 4. Gradle Execution-Engine Step Samples (JFR Inclusive Samples)",
        "",
        "| Gradle 9.7.1 Internal Step / Class | " + " | ".join(r["name"] for r in results) + " |",
        "| --- | " + " | ".join("---:" for _ in results) + " |",
    ]
    for step in [
        "IdentifyStep",
        "LoadPreviousExecutionStateStep",
        "SkipUpToDateStep",
        "DefaultExecutionStateChangeDetector",
        "BuildCacheStep",
        "TarBuildCacheEntryPacker",
        "CaptureMutableStateBeforeExecutionStep",
        "CaptureOutputsBeforeExecutionStep",
        "CaptureOutputsAfterExecutionStep",
        "CaptureIncrementalStateBeforeExecutionStep",
        "StoreExecutionStateStep",
        "ExecuteStep",
        "DefaultFileSystemSnapshotter",
        "BTreePersistentIndexedCache",
    ]:
        row(f"`{step}`", lambda r, s=step: (
            f"{r['jfr'].get('stepSamples', {}).get(s, {}).get('samples', 0)} "
            f"({r['jfr'].get('stepSamples', {}).get(s, {}).get('pct', 0)}%)"
        ))

    lines += [
        "",
        "### 5. Top 10 Slowest Tasks per Scenario",
        "",
    ]
    for r in results:
        lines.append(f"#### {r['name']}")
        lines.append("| Task | Outcome | Duration |")
        lines.append("| --- | --- | ---: |")
        for t in r["buildOps"].get("slowestTasks", [])[:10]:
            lines.append(f"| `{t['task']}` | `{t['outcome']}` | {t['durationMs']} ms |")
        lines.append("")

    md = "\n".join(lines) + "\n"
    pathlib.Path(args.out_md).write_text(md)
    print(md)


if __name__ == "__main__":
    main()
