#!/usr/bin/env python3
"""Aggregate N repeated paired Gradle 9.7.1 BuildOperation runs (Warm Local Cache vs Restored State)."""

import argparse
import json
import math
import pathlib
import statistics


def summarize_ops(ops_data: dict) -> dict:
    ops = ops_data.get("operations", {})

    def sum_matching(substrs):
        c, s, mx = 0, 0, 0
        for k, v in ops.items():
            if any(sub in k for sub in substrs):
                c += v["count"]
                s += v["sumMs"]
                mx = max(mx, v["maxMs"])
        return {"count": c, "sumMs": s, "maxMs": mx}

    exec_task = sum_matching(["ExecuteTaskBuildOperationType"])
    exec_action = sum_matching(["ExecuteTaskActionBuildOperationType"])
    snap_inputs = sum_matching(["SnapshotTaskInputsBuildOperationType"])
    snap_mutable = sum_matching(["CaptureMutableStateBeforeExecutionStep", "CaptureOutputsBeforeExecutionStep"])
    snap_outputs_after = sum_matching(["SnapshotTaskOutputs", "SnapshotOutputs", "CaptureOutputsAfterExecutionStep"])
    local_load = sum_matching(["BuildCacheLocalLoadBuildOperationType"])
    remote_load = sum_matching(["BuildCacheRemoteLoadBuildOperationType"])
    unpack = sum_matching(["BuildCacheArchiveUnpackBuildOperationType"])
    local_store = sum_matching(["BuildCacheLocalStoreBuildOperationType"])
    cc_load = sum_matching(["ConfigurationCacheLoadBuildOperationType"])
    cc_store = sum_matching(["ConfigurationCacheStoreBuildOperationType"])
    configure = sum_matching(["ConfigureBuildBuildOperationType"])
    run_work = sum_matching(["RunRequestedWorkBuildOperationType"])
    run_build = sum_matching(["RunBuildBuildOperationType"])

    # CaptureMutableStateBeforeExecutionStep nests inside SnapshotTaskInputs.
    # BuildCacheArchiveUnpack nests inside BuildCacheLocalLoad.
    # The fourth top-level slice is whatever remains inside ExecuteTask: execution-history
    # I/O, post-exec output snapshotting, local cache store, and any remote load.
    # Those four slices are the partition used in the published n=1 table.
    history_and_post_exec = (
        exec_task["sumMs"]
        - exec_action["sumMs"]
        - snap_inputs["sumMs"]
        - local_load["sumMs"]
    )
    immutable_input_fingerprint = max(0, snap_inputs["sumMs"] - snap_mutable["sumMs"])
    local_lookup_only = max(0, local_load["sumMs"] - unpack["sumMs"])

    outcomes = ops_data.get("taskOutcomes", {})
    cache = ops_data.get("cacheMetrics", {})

    return {
        "runBuildMs": run_build["sumMs"],
        "configureBuildMs": configure["sumMs"],
        "runRequestedWorkMs": run_work["sumMs"],
        "configCacheLoadMs": cc_load["sumMs"],
        "configCacheStoreMs": cc_store["sumMs"],
        "executeTaskTotalMs": exec_task["sumMs"],
        "snapshotTaskInputsMs": snap_inputs["sumMs"],
        "snapshotTaskInputsCount": snap_inputs["count"],
        "captureMutableBeforeMs": snap_mutable["sumMs"],
        "immutableInputFingerprintMs": immutable_input_fingerprint,
        "buildCacheLocalLoadMs": local_load["sumMs"],
        "buildCacheArchiveUnpackMs": unpack["sumMs"],
        "buildCacheLookupOnlyMs": local_lookup_only,
        "executeTaskActionMs": exec_action["sumMs"],
        "historyAndPostExecMs": history_and_post_exec,
        "snapshotOutputsAfterMs": snap_outputs_after["sumMs"],
        "buildCacheLocalStoreMs": local_store["sumMs"],
        "buildCacheRemoteLoadMs": remote_load["sumMs"],
        "localHits": cache.get("localHits", 0),
        "unpackEntries": cache.get("unpackEntryCount", 0),
        "unpackBytes": cache.get("unpackArchiveBytes", 0),
        "utdCount": outcomes.get("UP-TO-DATE", {}).get("count", 0),
        "fcCount": outcomes.get("FROM-CACHE", {}).get("count", 0),
        "exCount": outcomes.get("EXECUTED", {}).get("count", 0),
        "utdMs": outcomes.get("UP-TO-DATE", {}).get("sumMs", 0),
        "fcMs": outcomes.get("FROM-CACHE", {}).get("sumMs", 0),
        "exMs": outcomes.get("EXECUTED", {}).get("sumMs", 0),
    }


def percentile(sorted_vals, p):
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return float(sorted_vals[0])
    pos = (len(sorted_vals) - 1) * p
    lo = int(math.floor(pos))
    hi = int(math.ceil(pos))
    if lo == hi:
        return float(sorted_vals[lo])
    return sorted_vals[lo] + (sorted_vals[hi] - sorted_vals[lo]) * (pos - lo)


def calc_stats(vals):
    if not vals:
        return {"n": 0, "median": 0, "p25": 0, "p75": 0, "iqr": 0, "mean": 0, "sd": 0, "min": 0, "max": 0}
    s = sorted(float(v) for v in vals)
    p25 = percentile(s, 0.25)
    p75 = percentile(s, 0.75)
    return {
        "n": len(s),
        "median": round(statistics.median(s), 2),
        "p25": round(p25, 2),
        "p75": round(p75, 2),
        "iqr": round(p75 - p25, 2),
        "mean": round(statistics.mean(s), 2),
        "sd": round(statistics.stdev(s), 2) if len(s) > 1 else 0.0,
        "min": round(s[0], 2),
        "max": round(s[-1], 2),
    }


def fmt_ms(st):
    return (
        f"**{st['median']:.0f} ms** "
        f"(IQR {st['p25']:.0f}–{st['p75']:.0f}, "
        f"min {st['min']:.0f}, max {st['max']:.0f}, "
        f"mean {st['mean']:.0f} ± {st['sd']:.0f})"
    )


def fmt_sec(st):
    return (
        f"**{st['median']/1000:.2f} s** "
        f"(IQR {st['p25']/1000:.2f}–{st['p75']/1000:.2f}, "
        f"min {st['min']/1000:.2f}, max {st['max']/1000:.2f}, "
        f"mean {st['mean']/1000:.2f} ± {st['sd']/1000:.2f})"
    )


def require(path: pathlib.Path) -> dict:
    if not path.is_file():
        raise SystemExit(f"missing profile: {path}")
    return json.loads(path.read_text())


def require_timing(timings: dict, key: str) -> int:
    if key not in timings:
        raise SystemExit(f"missing timing {key} in repeated-timings.env")
    return int(timings[key])


def distinct(runs, key):
    return sorted({r[key] for r in runs})


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--results-dir", required=True)
    ap.add_argument("--iterations", type=int, required=True)
    ap.add_argument("--out-json", required=True)
    ap.add_argument("--out-md", required=True)
    args = ap.parse_args()

    rdir = pathlib.Path(args.results_dir)
    timings = {}
    env_file = rdir / "repeated-timings.env"
    if env_file.exists():
        for line in env_file.read_text().splitlines():
            if "=" in line:
                k, v = line.strip().split("=", 1)
                timings[k] = int(v)

    local_runs = []
    restored_runs = []

    for i in range(1, args.iterations + 1):
        l_sum = summarize_ops(require(rdir / f"local_{i}-ops.json"))
        r_sum = summarize_ops(require(rdir / f"restored_{i}-ops.json"))
        l_sum["iter"] = i
        l_sum["wallMs"] = require_timing(timings, f"LOCAL_{i}_WALL_MS")
        r_sum["iter"] = i
        r_sum["restoreMs"] = require_timing(timings, f"RESTORE_{i}_MS")
        r_sum["wallMs"] = require_timing(timings, f"RESTORED_{i}_WALL_MS")
        r_sum["totalWithRestoreMs"] = r_sum["wallMs"] + r_sum["restoreMs"]
        for label, run in (("local", l_sum), ("restored", r_sum)):
            parts = (
                run["executeTaskActionMs"]
                + run["snapshotTaskInputsMs"]
                + run["buildCacheLocalLoadMs"]
                + run["historyAndPostExecMs"]
            )
            if parts != run["executeTaskTotalMs"]:
                raise SystemExit(
                    f"{label} iter {i}: ExecuteTask slices sum to {parts}, "
                    f"not {run['executeTaskTotalMs']}"
                )
        local_runs.append(l_sum)
        restored_runs.append(r_sum)

    metrics = [
        "wallMs",
        "runBuildMs",
        "configureBuildMs",
        "runRequestedWorkMs",
        "executeTaskTotalMs",
        "snapshotTaskInputsMs",
        "captureMutableBeforeMs",
        "immutableInputFingerprintMs",
        "buildCacheLocalLoadMs",
        "buildCacheArchiveUnpackMs",
        "buildCacheLookupOnlyMs",
        "executeTaskActionMs",
        "historyAndPostExecMs",
    ]

    summary = {
        "iterations": args.iterations,
        "localRuns": local_runs,
        "restoredRuns": restored_runs,
        "localStats": {m: calc_stats([r[m] for r in local_runs]) for m in metrics},
        "restoredStats": {m: calc_stats([r[m] for r in restored_runs]) for m in metrics},
        "pairedDeltaStats": {
            m: calc_stats([local_runs[idx][m] - restored_runs[idx][m] for idx in range(args.iterations)])
            for m in metrics
        },
        "restoreCliStats": calc_stats([r["restoreMs"] for r in restored_runs]),
        "restoredPlusRestoreWallStats": calc_stats([r["totalWithRestoreMs"] for r in restored_runs]),
    }

    pathlib.Path(args.out_json).write_text(json.dumps(summary, indent=2))

    ls = summary["localStats"]
    rs = summary["restoredStats"]
    ds = summary["pairedDeltaStats"]

    def signed_ms(metric):
        # restored − local. Negative means the restored build spent less worker time.
        return -ds[metric]["median"]

    def share_of_mean_gap(metric):
        gap = ds["executeTaskTotalMs"]["mean"]
        if gap == 0:
            return 0.0
        return ds[metric]["mean"] / gap * 100.0

    snap_counts = distinct(local_runs, "snapshotTaskInputsCount")
    hit_counts = distinct(local_runs, "localHits")
    unpack_counts = distinct(local_runs, "unpackEntries")
    unpack_mb = distinct(local_runs, "unpackBytes")

    def count_label(vals):
        if len(vals) == 1:
            return str(vals[0])
        return f"{vals[0]}–{vals[-1]}"

    lines = [
        f"## Repeated N={args.iterations} paired Gradle 9.7.1 profile (`android/nowinandroid`, ABBA)",
        "",
        (
            f"{args.iterations} pairs of cold-daemon builds (`--no-daemon --max-workers=3`) "
            f"on one `ubuntu-latest` VM. Odd pairs run Warm Local Build Cache first, even pairs run "
            f"Restored State first. Instrumentation is the `BuildOperationListener` only "
            f"(no JFR). The producer `~/.android/debug.keystore` is left in place, matching "
            f"Run 50014207175."
        ),
        "",
        f"### 1. Wall-clock and phase timings (N={args.iterations})",
        "",
        "| Phase | Warm Local Build Cache | Restored State (`--no-build-cache`) | Median paired delta (restored − local) |",
        "| --- | --- | --- | --- |",
        f"| **Gradle CLI wall-clock** | {fmt_sec(ls['wallMs'])} | {fmt_sec(rs['wallMs'])} | **{signed_ms('wallMs')/1000:+.2f} s** (mean {-ds['wallMs']['mean']/1000:+.2f} ± {ds['wallMs']['sd']/1000:.2f} s) |",
        f"| Local `agent-build-reuse restore` | — | {fmt_sec(summary['restoreCliStats'])} | — |",
        f"| `RunBuild` (daemon wall) | {fmt_sec(ls['runBuildMs'])} | {fmt_sec(rs['runBuildMs'])} | **{signed_ms('runBuildMs')/1000:+.2f} s** |",
        f"| `ConfigureBuild` | {fmt_sec(ls['configureBuildMs'])} | {fmt_sec(rs['configureBuildMs'])} | {signed_ms('configureBuildMs')/1000:+.2f} s |",
        f"| **`RunRequestedWork` (execution wall)** | {fmt_sec(ls['runRequestedWorkMs'])} | {fmt_sec(rs['runRequestedWorkMs'])} | **{signed_ms('runRequestedWorkMs')/1000:+.2f} s** (mean {-ds['runRequestedWorkMs']['mean']/1000:+.2f} ± {ds['runRequestedWorkMs']['sd']/1000:.2f} s) |",
        "",
        "### 2. Worker-time decomposition (`ExecuteTask` sum across 3 workers)",
        "",
        "Paired delta is the median of restored − local. Share is the mean paired delta divided by the mean `ExecuteTask` gap, so the four top-level rows sum to 100%.",
        "",
        "| Operation | Warm Local Build Cache | Restored State | Median paired delta (restored − local) | Share of mean gap |",
        "| --- | --- | --- | ---: | ---: |",
        f"| **`ExecuteTask` total** | {fmt_ms(ls['executeTaskTotalMs'])} | {fmt_ms(rs['executeTaskTotalMs'])} | **{signed_ms('executeTaskTotalMs'):+.0f} ms** | **100%** |",
        f"| 1. `[top-level]` `ExecuteTaskAction` | {fmt_ms(ls['executeTaskActionMs'])} | {fmt_ms(rs['executeTaskActionMs'])} | **{signed_ms('executeTaskActionMs'):+.0f} ms** | **{share_of_mean_gap('executeTaskActionMs'):.1f}%** |",
        f"| 2. `[top-level]` `SnapshotTaskInputs` ({count_label(snap_counts)} ops) | {fmt_ms(ls['snapshotTaskInputsMs'])} | {fmt_ms(rs['snapshotTaskInputsMs'])} | **{signed_ms('snapshotTaskInputsMs'):+.0f} ms** | **{share_of_mean_gap('snapshotTaskInputsMs'):.1f}%** |",
        f"| &nbsp;&nbsp;&nbsp;&nbsp;nested `CaptureMutableStateBeforeExecution` | {fmt_ms(ls['captureMutableBeforeMs'])} | {fmt_ms(rs['captureMutableBeforeMs'])} | {signed_ms('captureMutableBeforeMs'):+.0f} ms | — |",
        f"| &nbsp;&nbsp;&nbsp;&nbsp;immutable input fingerprint + cache key | {fmt_ms(ls['immutableInputFingerprintMs'])} | {fmt_ms(rs['immutableInputFingerprintMs'])} | {signed_ms('immutableInputFingerprintMs'):+.0f} ms | — |",
        f"| 3. `[top-level]` `BuildCacheLocalLoad` ({count_label(hit_counts)} hits) | {fmt_ms(ls['buildCacheLocalLoadMs'])} | {fmt_ms(rs['buildCacheLocalLoadMs'])} | **{signed_ms('buildCacheLocalLoadMs'):+.0f} ms** | **{share_of_mean_gap('buildCacheLocalLoadMs'):.1f}%** |",
        f"| &nbsp;&nbsp;&nbsp;&nbsp;nested `BuildCacheArchiveUnpack` ({count_label(unpack_counts)} entries, {count_label([round(v/1048576, 1) for v in unpack_mb])} MB) | {fmt_ms(ls['buildCacheArchiveUnpackMs'])} | {fmt_ms(rs['buildCacheArchiveUnpackMs'])} | {signed_ms('buildCacheArchiveUnpackMs'):+.0f} ms | — |",
        f"| &nbsp;&nbsp;&nbsp;&nbsp;local cache file lookup and open | {fmt_ms(ls['buildCacheLookupOnlyMs'])} | {fmt_ms(rs['buildCacheLookupOnlyMs'])} | {signed_ms('buildCacheLookupOnlyMs'):+.0f} ms | — |",
        f"| 4. `[top-level]` execution history + post-exec output snap | {fmt_ms(ls['historyAndPostExecMs'])} | {fmt_ms(rs['historyAndPostExecMs'])} | **{signed_ms('historyAndPostExecMs'):+.0f} ms** | **{share_of_mean_gap('historyAndPostExecMs'):.1f}%** |",
        "",
        f"### 3. Per-iteration measurements (i = 1..{args.iterations})",
        "",
        "| Iter | Order | Local wall | Restored wall (+ restore) | Local exec wall | Restored exec wall | Local `ExecuteTask` | Restored `ExecuteTask` | Local snap | Restored snap | Local unpack | Local `@TaskAction` | Restored `@TaskAction` |",
        "| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]

    for idx in range(args.iterations):
        lr = local_runs[idx]
        rr = restored_runs[idx]
        order = "local then restored" if (idx + 1) % 2 == 1 else "restored then local"
        lines.append(
            f"| {idx+1} | {order} | {lr['wallMs']/1000:.2f} s | {rr['wallMs']/1000:.2f} s (+{rr['restoreMs']/1000:.2f} s) | "
            f"{lr['runRequestedWorkMs']/1000:.2f} s | {rr['runRequestedWorkMs']/1000:.2f} s | "
            f"{lr['executeTaskTotalMs']} ms | {rr['executeTaskTotalMs']} ms | "
            f"{lr['snapshotTaskInputsMs']} ms | {rr['snapshotTaskInputsMs']} ms | "
            f"{lr['buildCacheArchiveUnpackMs']} ms | {lr['executeTaskActionMs']} ms | {rr['executeTaskActionMs']} ms |"
        )

    def outcome_line(title, runs):
        parts = []
        for key, label in (("fcCount", "FROM-CACHE"), ("exCount", "EXECUTED"), ("utdCount", "UP-TO-DATE")):
            vals = distinct(runs, key)
            shown = str(vals[0]) if len(vals) == 1 else f"{vals[0]}–{vals[-1]}"
            parts.append(f"{shown} {label}")
        varied = any(len(distinct(runs, key)) > 1 for key in ("fcCount", "exCount", "utdCount"))
        note = "varied across iterations" if varied else f"same on all {len(runs)} iterations"
        return f"{title} ({note}): " + " / ".join(parts)

    lines.append("")
    lines.append(outcome_line("Warm Local Cache task outcomes", local_runs) + ".")
    lines.append("")
    lines.append(outcome_line("Restored State task outcomes", restored_runs) + ".")

    md = "\n".join(lines) + "\n"
    pathlib.Path(args.out_md).write_text(md)
    print(md)


if __name__ == "__main__":
    main()
