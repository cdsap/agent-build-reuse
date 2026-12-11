#!/usr/bin/env python3
"""ABR-02 Benchmark Harness: Can Gradle project outputs and incremental history be transferred?

Runs Variants A-F across same-path and different-path checkouts, post-edit incremental builds,
and stale-state negative tests with full instrumentation and correctness verification.
"""
import argparse
import csv
import hashlib
import json
import os
import platform
import re
import shutil
import statistics
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent.parent
sys.path.insert(0, str(SCRIPT_DIR))
import http_cache_server  # noqa: E402

TASK_LINE_RE = re.compile(r"^> Task (:[A-Za-z0-9:_-]+)(?:\s+([A-Z-]+))?\s*$")

DETERMINISTIC_OUTPUTS_JVM = [
    "core-java/build/libs/core-java-1.0.0.jar",
    "feature-kotlin/build/libs/feature-kotlin-1.0.0.jar",
    "feature-kotlin/build/generated/abr02/feature-manifest.txt",
    "feature-kotlin/build/generated/abr02/feature-index-report.txt",
    "app/build/libs/app-1.0.0.jar",
]

DETERMINISTIC_OUTPUTS_ANDROID = [
    "feature/build/generated/abr02/android-feature-manifest.txt",
    "feature/build/generated/abr02/android-index-report.txt",
]

OUTPUT_ALLOWLIST_ANDROID = [
    "core/build",
    "feature/build",
    "app/build",
]

OUTPUT_ALLOWLIST_JVM = [
    "core-java/build/classes",
    "core-java/build/generated",
    "core-java/build/libs",
    "core-java/build/resources",
    "core-java/build/tmp",
    "feature-kotlin/build/classes",
    "feature-kotlin/build/libs",
    "feature-kotlin/build/kotlin",
    "feature-kotlin/build/generated",
    "feature-kotlin/build/local-state",
    "feature-kotlin/build/tmp",
    "app/build/classes",
    "app/build/libs",
    "app/build/kotlin",
    "app/build/test-results",
    "app/build/reports/tests",
    "app/build/tmp",
]


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while True:
            chunk = f.read(16384)
            if not chunk:
                break
            h.update(chunk)
    return "sha256:" + h.hexdigest()


def hash_outputs(project_dir: Path, rel_paths: list[str]) -> dict[str, str]:
    result = {}
    for rel in rel_paths:
        p = project_dir / rel
        result[rel] = sha256_file(p) if p.is_file() else "MISSING"
    return result


def parse_task_outcomes(output: str) -> dict[str, str]:
    outcomes = {}
    for line in output.splitlines():
        m = TASK_LINE_RE.match(line.strip())
        if m:
            task_path = m.group(1)
            status = m.group(2) or "EXECUTED"
            outcomes[task_path] = status
    return outcomes


def summarize_outcomes(outcomes: dict[str, str]) -> dict[str, int]:
    counts = {
        "EXECUTED": 0,
        "UP-TO-DATE": 0,
        "FROM-CACHE": 0,
        "NO-SOURCE": 0,
        "SKIPPED": 0,
        "FAILED": 0,
    }
    for status in outcomes.values():
        counts[status] = counts.get(status, 0) + 1
    return counts


def parse_kotlin_reports(project_dir: Path) -> list[str]:
    reports_dir = project_dir / "build" / "abr02-kotlin-reports"
    if not reports_dir.is_dir():
        return []
    summaries = []
    for report_file in sorted(reports_dir.glob("*.txt")):
        text = report_file.read_text(encoding="utf-8", errors="replace")
        for line in text.splitlines():
            stripped = line.strip()
            if any(
                k in stripped
                for k in (
                    "Task '",
                    "Execution strategy:",
                    "Non-incremental",
                    "Incremental compilation",
                    "Number of lines analyzed:",
                    "Compiled",
                    "Time metrics:",
                    "Total time:",
                )
            ):
                summaries.append(stripped)
    return summaries


def run_gradle(
    project_dir: Path,
    gradlew: Path,
    tasks: list[str],
    gradle_user_home: Path,
    extra_args: list[str] | None = None,
    allow_failure: bool = False,
) -> dict:
    reports_dir = project_dir / "build" / "abr02-kotlin-reports"
    if reports_dir.exists():
        shutil.rmtree(reports_dir)
    reports_dir.mkdir(parents=True, exist_ok=True)

    env = os.environ.copy()
    env["GRADLE_USER_HOME"] = str(gradle_user_home)
    cmd = [
        str(gradlew),
        "-p",
        str(project_dir),
        *tasks,
        "--no-daemon",
        "--no-configuration-cache",
        "--console=plain",
        "-Pkotlin.build.report.output=FILE",
        f"-Pkotlin.build.report.file.output_dir={reports_dir}",
    ]
    if extra_args:
        cmd.extend(extra_args)

    t0 = time.perf_counter()
    proc = subprocess.run(cmd, env=env, text=True, capture_output=True)
    elapsed_ms = (time.perf_counter() - t0) * 1000.0

    combined = proc.stdout + "\n" + proc.stderr
    if proc.returncode != 0 and not allow_failure:
        raise RuntimeError(
            f"Gradle failed (exit {proc.returncode}) in {project_dir}:\nCMD: {' '.join(cmd)}\n{combined[-4000:]}"
        )

    outcomes = parse_task_outcomes(combined)
    local_state_warm = "ABR02_LOCAL_STATE_TASK warmLocalState=true" in combined
    return {
        "exit_code": proc.returncode,
        "wall_ms": round(elapsed_ms, 2),
        "task_outcomes": outcomes,
        "outcome_counts": summarize_outcomes(outcomes),
        "local_state_warm": local_state_warm,
        "kotlin_reports": parse_kotlin_reports(project_dir),
    }


def detect_gradle_version_dir(project_dir: Path) -> str:
    dot_gradle = project_dir / ".gradle"
    if not dot_gradle.is_dir():
        raise RuntimeError(f"No .gradle directory found in {project_dir}")
    for child in sorted(dot_gradle.iterdir()):
        if child.is_dir() and re.match(r"^\d+\.\d+", child.name):
            return child.name
    raise RuntimeError(f"No versioned .gradle/<version> directory found in {dot_gradle}")


def archive_allowlist(
    project_dir: Path,
    allowlist: list[str],
    archive_path: Path,
    metadata: dict,
    include_quiesced_lock_headers: bool = True,
) -> dict:
    """Archive an explicit allowlist from a quiesced Gradle workspace.

    Note: Gradle's PersistentCache stores clean-shutdown state in 17-byte `<cache>.lock` header
    files. Archiving MUST only happen after all Gradle daemons/writers have quiesced.
    """
    t0 = time.perf_counter()
    file_count = 0
    uncompressed_bytes = 0
    per_dir_bytes: dict[str, int] = {}

    archive_path.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(archive_path, "w:gz", compresslevel=6) as tar:
        for rel_root in allowlist:
            root_path = project_dir / rel_root
            if not root_path.exists():
                continue
            dir_bytes = 0
            if root_path.is_dir():
                tar.add(root_path, arcname=root_path.relative_to(project_dir).as_posix(), recursive=False)
            for path in sorted(root_path.rglob("*")):
                if path.is_dir():
                    tar.add(path, arcname=path.relative_to(project_dir).as_posix(), recursive=False)
                    continue
                if not path.is_file():
                    continue
                if path.name == "gc.properties":
                    continue
                if path.name.endswith(".lock") and not include_quiesced_lock_headers:
                    continue
                arcname = path.relative_to(project_dir).as_posix()
                tar.add(path, arcname=arcname, recursive=False)
                size = path.stat().st_size
                file_count += 1
                uncompressed_bytes += size
                dir_bytes += size
            per_dir_bytes[rel_root] = dir_bytes

    pack_ms = (time.perf_counter() - t0) * 1000.0
    compressed_bytes = archive_path.stat().st_size
    digest = sha256_file(archive_path)
    meta_out = {
        **metadata,
        "archive": archive_path.name,
        "digest": digest,
        "file_count": file_count,
        "uncompressed_bytes": uncompressed_bytes,
        "compressed_bytes": compressed_bytes,
        "pack_ms": round(pack_ms, 2),
        "per_directory_bytes": per_dir_bytes,
    }
    meta_path = archive_path.with_suffix(".meta.json")
    meta_path.write_text(json.dumps(meta_out, indent=2), encoding="utf-8")
    return meta_out


def restore_archive_safe(
    archive_path: Path,
    meta: dict,
    target_dir: Path,
    expected_env: dict,
    require_same_path: bool = False,
) -> tuple[bool, float, str]:
    t0 = time.perf_counter()
    for key in ("gradle_version", "java_version", "os_name", "os_arch"):
        if meta.get(key) != expected_env.get(key):
            return False, round((time.perf_counter() - t0) * 1000.0, 2), f"INCOMPATIBLE_{key.upper()}"
    if require_same_path and meta.get("workspace_path") != str(target_dir):
        return False, round((time.perf_counter() - t0) * 1000.0, 2), "INCOMPATIBLE_WORKSPACE_PATH"

    actual_digest = sha256_file(archive_path)
    if actual_digest != meta["digest"]:
        return False, round((time.perf_counter() - t0) * 1000.0, 2), "DIGEST_MISMATCH"

    with tarfile.open(archive_path, "r:gz") as tar:
        members = tar.getmembers()
        for member in members:
            if member.islnk() or member.issym() or member.isdev():
                return False, round((time.perf_counter() - t0) * 1000.0, 2), "UNSAFE_LINK_OR_DEVICE"
            if member.name.startswith("/") or ".." in Path(member.name).parts:
                return False, round((time.perf_counter() - t0) * 1000.0, 2), "PATH_TRAVERSAL"
        for member in members:
            dest = (target_dir / member.name).resolve()
            if not str(dest).startswith(str(target_dir.resolve())):
                return False, round((time.perf_counter() - t0) * 1000.0, 2), "ESCAPE_TARGET"
            if member.isdir():
                dest.mkdir(parents=True, exist_ok=True)
            elif member.isfile():
                dest.parent.mkdir(parents=True, exist_ok=True)
                with tar.extractfile(member) as src, dest.open("wb") as dst:
                    shutil.copyfileobj(src, dst)

    restore_ms = (time.perf_counter() - t0) * 1000.0
    return True, round(restore_ms, 2), "OK"


def copy_clean_fixture(fixture_src: Path, dest: Path):
    if dest.exists():
        shutil.rmtree(dest)
    shutil.copytree(
        fixture_src,
        dest,
        ignore=shutil.ignore_patterns(".gradle", "build", ".idea"),
    )


def apply_feature_edit(project_dir: Path, version_tag: str, syntax_error: bool = False):
    target = project_dir / "feature-kotlin/src/main/kotlin/com/example/abr02/feature/FeatureEngine.kt"
    if syntax_error:
        target.write_text(
            "package com.example.abr02.feature\nobject FeatureEngine { fun broken( = }\n",
            encoding="utf-8",
        )
    else:
        target.write_text(
            f"""package com.example.abr02.feature

import com.example.abr02.core.CoreRegistry
import com.example.abr02.core.GreetingFormatter

object FeatureEngine {{
    const val FEATURE_VERSION: String = "{version_tag}"

    fun computeSummary(name: String, revision: Int): String {{
        val greeting = GreetingFormatter.format(name, revision)
        val keys = CoreRegistry.defaultKeys().size
        return "$FEATURE_VERSION|$greeting|keys=$keys|sum=${{GreetingFormatter.checksum(greeting)}}"
    }}
}}
""",
            encoding="utf-8",
        )


def run_jvm_spike(repetitions: int, out_dir: Path):
    fixture_src = REPO_ROOT / "benchmarks" / "fixtures" / "jvm-multi-module"
    gradlew = REPO_ROOT / "gradlew"
    out_dir.mkdir(parents=True, exist_ok=True)

    work_root = Path(tempfile.mkdtemp(prefix="abr02-jvm-"))
    print(f"Working directory: {work_root}", flush=True)

    cache_storage = work_root / "http-cache"
    server, cache_state = http_cache_server.start_server(cache_storage, "127.0.0.1", 0)
    cache_port = server.server_address[1]
    cache_url = f"http://127.0.0.1:{cache_port}/cache/"

    shared_gradle_home = Path(os.environ.get("GRADLE_USER_HOME", str(Path.home() / ".gradle")))
    tasks = [":app:assemble", ":app:test"]

    try:
        # 1. Pre-provision dependencies & populate warm native remote HTTP cache for final source
        warmup_dir = work_root / "warmup-cache-seed"
        copy_clean_fixture(fixture_src, warmup_dir)
        apply_feature_edit(warmup_dir, "v1-final")
        print("Pre-provisioning dependencies and seeding native HTTP remote cache...", flush=True)
        cache_state.reset_stats()
        seed_run = run_gradle(
            warmup_dir,
            gradlew,
            tasks,
            shared_gradle_home,
            [
                "-Pabr02.localCache=false",
                f"-Pabr02.remoteCacheUrl={cache_url}",
                "-Pabr02.remoteCachePush=true",
            ],
        )
        seed_cache_stats = cache_state.snapshot_stats()
        print(f"Seeded HTTP cache: {seed_cache_stats}", flush=True)
        gradle_ver = detect_gradle_version_dir(warmup_dir)
        shutil.rmtree(warmup_dir)

        java_ver_proc = subprocess.run(["java", "-version"], capture_output=True, text=True)
        java_ver_line = (java_ver_proc.stderr or java_ver_proc.stdout).splitlines()[0]
        env_meta = {
            "gradle_version": gradle_ver,
            "java_version": java_ver_line,
            "os_name": platform.system(),
            "os_arch": platform.machine(),
        }

        # 2. Producer: 3 iterations (valid -> failed -> final valid)
        same_path_ws = work_root / "workspace-same"
        diff_path_ws = work_root / "workspace-different-checkout-path"
        copy_clean_fixture(fixture_src, same_path_ws)

        print("Producer iteration 1 (valid)...", flush=True)
        apply_feature_edit(same_path_ws, "v1-iter1")
        prod_iter1 = run_gradle(
            same_path_ws,
            gradlew,
            tasks,
            shared_gradle_home,
            ["-Pabr02.localCache=false"],
        )

        print("Producer iteration 2 (intentional failure)...", flush=True)
        apply_feature_edit(same_path_ws, "v1-iter2-broken", syntax_error=True)
        prod_iter2 = run_gradle(
            same_path_ws,
            gradlew,
            tasks,
            shared_gradle_home,
            ["-Pabr02.localCache=false"],
            allow_failure=True,
        )
        assert prod_iter2["exit_code"] != 0, "Iteration 2 was expected to fail"

        print("Producer iteration 3 (final valid, quiesced)...", flush=True)
        apply_feature_edit(same_path_ws, "v1-final")
        prod_iter3 = run_gradle(
            same_path_ws,
            gradlew,
            tasks,
            shared_gradle_home,
            ["-Pabr02.localCache=false"],
        )
        baseline_outputs_final = hash_outputs(same_path_ws, DETERMINISTIC_OUTPUTS_JVM)

        # Archive explicit allowlists from quiesced producer workspace
        archives_dir = work_root / "archives"
        history_paths = [
            f".gradle/{gradle_ver}/executionHistory",
            f".gradle/{gradle_ver}/fileHashes",
            f".gradle/{gradle_ver}/fileChanges",
            f".gradle/{gradle_ver}/checksums",
            ".gradle/buildOutputCleanup",
        ]
        meta_outputs_only = archive_allowlist(
            same_path_ws,
            OUTPUT_ALLOWLIST_JVM,
            archives_dir / "outputs-only.tar.gz",
            {**env_meta, "profile": "outputs-only", "workspace_path": str(same_path_ws)},
            include_quiesced_lock_headers=False,
        )
        meta_full_state = archive_allowlist(
            same_path_ws,
            OUTPUT_ALLOWLIST_JVM + history_paths,
            archives_dir / "outputs-and-history.tar.gz",
            {**env_meta, "profile": "outputs-and-history", "workspace_path": str(same_path_ws)},
            include_quiesced_lock_headers=True,
        )
        meta_no_lock_headers = archive_allowlist(
            same_path_ws,
            OUTPUT_ALLOWLIST_JVM + history_paths,
            archives_dir / "outputs-and-history-no-lock-headers.tar.gz",
            {**env_meta, "profile": "outputs-and-history-no-lock-headers", "workspace_path": str(same_path_ws)},
            include_quiesced_lock_headers=False,
        )

        # Clean reference hashes for post-edit (+1 Kotlin edit)
        ref_edit_dir = work_root / "ref-edit-clean"
        copy_clean_fixture(fixture_src, ref_edit_dir)
        apply_feature_edit(ref_edit_dir, "v1-post-edit")
        run_gradle(ref_edit_dir, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        baseline_outputs_edited = hash_outputs(ref_edit_dir, DETERMINISTIC_OUTPUTS_JVM)
        shutil.rmtree(ref_edit_dir)

        # Preserve a copy of Variant F warm workspace
        warm_f_template = work_root / "warm-f-template"
        shutil.copytree(same_path_ws, warm_f_template)
        shutil.rmtree(same_path_ws)

        def measure_variant(variant: str, path_mode: str, rep: int) -> dict:
            ws = same_path_ws if path_mode == "same-path" else diff_path_ws
            if ws.exists():
                shutil.rmtree(ws)

            restore_ms = 0.0
            restore_status = "NONE"

            if variant == "F":
                shutil.copytree(warm_f_template, ws)
            else:
                copy_clean_fixture(fixture_src, ws)
                apply_feature_edit(ws, "v1-final")

            if variant == "C":
                ok, restore_ms, restore_status = restore_archive_safe(
                    archives_dir / "outputs-only.tar.gz", meta_outputs_only, ws, env_meta
                )
                assert ok, f"Restore failed unexpectedly: {restore_status}"
            elif variant in ("D", "E"):
                ok, restore_ms, restore_status = restore_archive_safe(
                    archives_dir / "outputs-and-history.tar.gz", meta_full_state, ws, env_meta
                )
                assert ok, f"Restore failed unexpectedly: {restore_status}"

            extra = ["-Pabr02.localCache=false"]
            if variant in ("B", "C", "D"):
                extra.extend([f"-Pabr02.remoteCacheUrl={cache_url}", "-Pabr02.remoteCachePush=false"])

            cache_state.reset_stats()
            ident_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, extra)
            ident_cache_stats = cache_state.snapshot_stats()
            ident_outputs = hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM)
            ident_correct = ident_outputs == baseline_outputs_final

            # Clear Kotlin build reports before measuring post-edit incremental build
            kr_dir = ws / "build" / "reports" / "kotlin-build"
            if kr_dir.exists():
                shutil.rmtree(kr_dir)

            apply_feature_edit(ws, "v1-post-edit")
            cache_state.reset_stats()
            edit_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, extra)
            edit_cache_stats = cache_state.snapshot_stats()
            edit_outputs = hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM)
            edit_correct = edit_outputs == baseline_outputs_edited

            shutil.rmtree(ws)
            return {
                "variant": variant,
                "path_mode": path_mode,
                "repetition": rep,
                "restore_ms": restore_ms,
                "restore_status": restore_status,
                "identical_gradle_ms": ident_run["wall_ms"],
                "identical_total_ms": round(restore_ms + ident_run["wall_ms"], 2),
                "identical_outcomes": ident_run["outcome_counts"],
                "identical_task_map": ident_run["task_outcomes"],
                "identical_local_state_warm": ident_run["local_state_warm"],
                "identical_cache_stats": ident_cache_stats,
                "identical_correct": ident_correct,
                "edit_gradle_ms": edit_run["wall_ms"],
                "edit_outcomes": edit_run["outcome_counts"],
                "edit_task_map": edit_run["task_outcomes"],
                "edit_kotlin_reports": edit_run["kotlin_reports"][:20],
                "edit_cache_stats": edit_cache_stats,
                "edit_correct": edit_correct,
            }

        scenarios = [
            ("A", "same-path"),
            ("B", "same-path"),
            ("C", "same-path"),
            ("D", "same-path"),
            ("E", "same-path"),
            ("F", "same-path"),
            ("B", "diff-path"),
            ("C", "diff-path"),
            ("D", "diff-path"),
            ("E", "diff-path"),
        ]

        measurements = []
        for rep in range(1, repetitions + 1):
            for variant, path_mode in scenarios:
                print(f"[Rep {rep}/{repetitions}] Variant {variant} ({path_mode})...", flush=True)
                rec = measure_variant(variant, path_mode, rep)
                print(
                    f"   total={rec['identical_total_ms']:.0f}ms (restore={rec['restore_ms']:.0f}ms, gradle={rec['identical_gradle_ms']:.0f}ms) "
                    f"outcomes={rec['identical_outcomes']} http_hits={rec['identical_cache_stats']['get_hits']} "
                    f"ok={rec['identical_correct']} | post-edit={rec['edit_gradle_ms']:.0f}ms edit_ok={rec['edit_correct']}",
                    flush=True,
                )
                measurements.append(rec)

        # Diagnostic experiment: what happens if *.lock state headers are stripped from .gradle?
        print("Running lock-header diagnostic (without *.lock files)...", flush=True)
        ws = same_path_ws
        copy_clean_fixture(fixture_src, ws)
        apply_feature_edit(ws, "v1-final")
        ok, _, _ = restore_archive_safe(
            archives_dir / "outputs-and-history-no-lock-headers.tar.gz", meta_no_lock_headers, ws, env_meta
        )
        assert ok
        no_lock_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        shutil.rmtree(ws)

        # 3. Stale-state negative tests
        print("Running stale-state negative tests...", flush=True)
        negative_tests = {}

        # Neg 1: Changed source input after restore
        copy_clean_fixture(fixture_src, ws)
        apply_feature_edit(ws, "v1-final")
        ok, _, _ = restore_archive_safe(archives_dir / "outputs-and-history.tar.gz", meta_full_state, ws, env_meta)
        assert ok
        apply_feature_edit(ws, "v1-post-edit")
        neg1_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        negative_tests["changed_input"] = {
            "passed": hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM) == baseline_outputs_edited,
            "outcomes": neg1_run["outcome_counts"],
        }
        shutil.rmtree(ws)

        # Neg 2: Deleted output file after restore
        copy_clean_fixture(fixture_src, ws)
        apply_feature_edit(ws, "v1-final")
        ok, _, _ = restore_archive_safe(archives_dir / "outputs-and-history.tar.gz", meta_full_state, ws, env_meta)
        assert ok
        (ws / "feature-kotlin/build/generated/abr02/feature-manifest.txt").unlink()
        (ws / "app/build/libs/app-1.0.0.jar").unlink()
        neg2_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        negative_tests["deleted_output"] = {
            "passed": hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM) == baseline_outputs_final,
            "outcomes": neg2_run["outcome_counts"],
        }
        shutil.rmtree(ws)

        # Neg 3: Tampered archive
        tampered_archive = archives_dir / "tampered.tar.gz"
        shutil.copy(archives_dir / "outputs-and-history.tar.gz", tampered_archive)
        with tampered_archive.open("ab") as f:
            f.write(b"TAMPERED")
        copy_clean_fixture(fixture_src, ws)
        apply_feature_edit(ws, "v1-final")
        ok, _, reason = restore_archive_safe(tampered_archive, meta_full_state, ws, env_meta)
        neg3_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        negative_tests["tampered_artifact"] = {
            "rejected_as_expected": (not ok and reason == "DIGEST_MISMATCH"),
            "rejection_reason": reason,
            "fallback_build_correct": hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM) == baseline_outputs_final,
        }
        shutil.rmtree(ws)

        # Neg 4: Incompatible toolchain
        copy_clean_fixture(fixture_src, ws)
        apply_feature_edit(ws, "v1-final")
        wrong_env = {**env_meta, "gradle_version": "8.0.0-incompatible"}
        ok, _, reason = restore_archive_safe(archives_dir / "outputs-and-history.tar.gz", meta_full_state, ws, wrong_env)
        neg4_run = run_gradle(ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        negative_tests["incompatible_toolchain"] = {
            "rejected_as_expected": (not ok and reason == "INCOMPATIBLE_GRADLE_VERSION"),
            "rejection_reason": reason,
            "fallback_build_correct": hash_outputs(ws, DETERMINISTIC_OUTPUTS_JVM) == baseline_outputs_final,
        }
        shutil.rmtree(ws)

        summary_rows = []
        for variant, path_mode in scenarios:
            group = [m for m in measurements if m["variant"] == variant and m["path_mode"] == path_mode]
            totals = [m["identical_total_ms"] for m in group]
            gradles = [m["identical_gradle_ms"] for m in group]
            restores = [m["restore_ms"] for m in group]
            edits = [m["edit_gradle_ms"] for m in group]
            rep_last = group[-1]
            summary_rows.append({
                "variant": variant,
                "path_mode": path_mode,
                "n": len(group),
                "median_total_ms": round(statistics.median(totals), 2),
                "min_total_ms": round(min(totals), 2),
                "max_total_ms": round(max(totals), 2),
                "median_restore_ms": round(statistics.median(restores), 2),
                "median_gradle_ms": round(statistics.median(gradles), 2),
                "median_edit_ms": round(statistics.median(edits), 2),
                "all_identical_correct": all(m["identical_correct"] for m in group),
                "all_edit_correct": all(m["edit_correct"] for m in group),
                "sample_identical_outcomes": rep_last["identical_outcomes"],
                "sample_edit_outcomes": rep_last["edit_outcomes"],
                "sample_http_hits": rep_last["identical_cache_stats"]["get_hits"],
                "sample_local_state_warm": rep_last["identical_local_state_warm"],
            })

        report = {
            "environment": env_meta,
            "repetitions": repetitions,
            "producer": {
                "seed_remote_cache_ms": seed_run["wall_ms"],
                "seed_remote_cache_stats": seed_cache_stats,
                "iter1_ms": prod_iter1["wall_ms"],
                "iter2_failed_exit": prod_iter2["exit_code"],
                "iter3_final_ms": prod_iter3["wall_ms"],
                "iter3_outcomes": prod_iter3["outcome_counts"],
            },
            "archives": {
                "outputs_only": meta_outputs_only,
                "outputs_and_history": meta_full_state,
                "outputs_and_history_no_lock_headers": meta_no_lock_headers,
            },
            "diagnostics": {
                "without_quiesced_lock_headers_outcomes": no_lock_run["outcome_counts"],
            },
            "summary": summary_rows,
            "negative_tests": negative_tests,
            "raw_measurements": measurements,
        }

        raw_json = out_dir / "abr02-jvm-raw.json"
        raw_json.write_text(json.dumps(report, indent=2), encoding="utf-8")

        csv_path = out_dir / "abr02-jvm-summary.csv"
        with csv_path.open("w", newline="", encoding="utf-8") as f:
            writer = csv.DictWriter(
                f,
                fieldnames=[
                    "variant", "path_mode", "n",
                    "median_total_ms", "min_total_ms", "max_total_ms",
                    "median_restore_ms", "median_gradle_ms", "median_edit_ms",
                    "sample_http_hits", "all_identical_correct", "all_edit_correct",
                ],
            )
            writer.writeheader()
            for row in summary_rows:
                writer.writerow({k: row[k] for k in writer.fieldnames})

        print("\n=== ABR-02 JVM SUMMARY ===", flush=True)
        for row in summary_rows:
            print(
                f"  {row['variant']} ({row['path_mode']:9s}): median_total={row['median_total_ms']:7.1f}ms "
                f"[{row['min_total_ms']:.0f}-{row['max_total_ms']:.0f}] "
                f"restore={row['median_restore_ms']:4.1f}ms edit={row['median_edit_ms']:6.1f}ms "
                f"http_hits={row['sample_http_hits']} outcomes={row['sample_identical_outcomes']} "
                f"ok={row['all_identical_correct']}/{row['all_edit_correct']}",
                flush=True,
            )
        print("Lock-header diagnostic (without *.lock):", no_lock_run["outcome_counts"], flush=True)
        print("Negative tests:", json.dumps(negative_tests, indent=2), flush=True)
        print(f"Wrote {raw_json} and {csv_path}", flush=True)
    finally:
        server.shutdown()
        shutil.rmtree(work_root, ignore_errors=True)


def apply_android_feature_edit(project_dir: Path, version_tag: str, syntax_error: bool = False):
    target = project_dir / "feature/src/main/java/com/example/abr02/android/feature/AndroidFeatureService.kt"
    if syntax_error:
        target.write_text(
            "package com.example.abr02.android.feature\nobject AndroidFeatureService { fun broken( = }\n",
            encoding="utf-8",
        )
    else:
        target.write_text(
            f"""package com.example.abr02.android.feature

import com.example.abr02.android.core.AndroidCoreModel

object AndroidFeatureService {{
    const val VERSION: String = "{version_tag}"

    fun banner(label: String): String = "$VERSION::${{AndroidCoreModel.describe(label, 1)}}"
}}
""",
            encoding="utf-8",
        )


def run_android_spike(repetitions: int, out_dir: Path, gradle_cmd: str):
    fixture_src = REPO_ROOT / "benchmarks" / "fixtures" / "android-multi-module"
    gradlew = Path(gradle_cmd)
    out_dir.mkdir(parents=True, exist_ok=True)
    work_root = Path(tempfile.mkdtemp(prefix="abr02-android-"))
    cache_storage = work_root / "http-cache"
    server, cache_state = http_cache_server.start_server(cache_storage, "127.0.0.1", 0)
    cache_url = f"http://127.0.0.1:{server.server_address[1]}/cache/"
    shared_gradle_home = Path(os.environ.get("GRADLE_USER_HOME", str(Path.home() / ".gradle")))
    tasks = [":app:assembleDebug"]

    try:
        warmup_dir = work_root / "warmup"
        copy_clean_fixture(fixture_src, warmup_dir)
        apply_android_feature_edit(warmup_dir, "v1-final")
        run_gradle(
            warmup_dir,
            gradlew,
            tasks,
            shared_gradle_home,
            ["-Pabr02.localCache=false", f"-Pabr02.remoteCacheUrl={cache_url}", "-Pabr02.remoteCachePush=true"],
        )
        gradle_ver = detect_gradle_version_dir(warmup_dir)
        shutil.rmtree(warmup_dir)

        java_ver_proc = subprocess.run(["java", "-version"], capture_output=True, text=True)
        env_meta = {
            "gradle_version": gradle_ver,
            "java_version": (java_ver_proc.stderr or java_ver_proc.stdout).splitlines()[0],
            "os_name": platform.system(),
            "os_arch": platform.machine(),
        }

        same_ws = work_root / "android-same"
        diff_ws = work_root / "android-diff-checkout"
        copy_clean_fixture(fixture_src, same_ws)
        apply_android_feature_edit(same_ws, "v1-iter1")
        run_gradle(same_ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        apply_android_feature_edit(same_ws, "v1-broken", syntax_error=True)
        failed = run_gradle(same_ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"], allow_failure=True)
        assert failed["exit_code"] != 0
        apply_android_feature_edit(same_ws, "v1-final")
        run_gradle(same_ws, gradlew, tasks, shared_gradle_home, ["-Pabr02.localCache=false"])
        baseline = hash_outputs(same_ws, DETERMINISTIC_OUTPUTS_ANDROID)

        archives_dir = work_root / "archives"
        history_paths = [
            f".gradle/{gradle_ver}/executionHistory",
            f".gradle/{gradle_ver}/fileHashes",
            f".gradle/{gradle_ver}/fileChanges",
            f".gradle/{gradle_ver}/checksums",
            ".gradle/buildOutputCleanup",
        ]
        meta_full = archive_allowlist(
            same_ws,
            OUTPUT_ALLOWLIST_ANDROID + history_paths,
            archives_dir / "android-outputs-and-history.tar.gz",
            {**env_meta, "profile": "outputs-and-history", "workspace_path": str(same_ws)},
            include_quiesced_lock_headers=True,
        )
        shutil.rmtree(same_ws)

        rows = []
        for variant, path_mode in [("A", "same-path"), ("B", "same-path"), ("D", "same-path"), ("D", "diff-path")]:
            for rep in range(1, repetitions + 1):
                ws = same_ws if path_mode == "same-path" else diff_ws
                copy_clean_fixture(fixture_src, ws)
                apply_android_feature_edit(ws, "v1-final")
                restore_ms = 0.0
                if variant == "D":
                    ok, restore_ms, status = restore_archive_safe(
                        archives_dir / "android-outputs-and-history.tar.gz", meta_full, ws, env_meta
                    )
                    assert ok, f"Restore failed: {status}"
                extra = ["-Pabr02.localCache=false"]
                if variant in ("B", "D"):
                    extra.extend([f"-Pabr02.remoteCacheUrl={cache_url}", "-Pabr02.remoteCachePush=false"])
                res = run_gradle(ws, gradlew, tasks, shared_gradle_home, extra)
                rows.append({
                    "variant": variant,
                    "path_mode": path_mode,
                    "repetition": rep,
                    "restore_ms": restore_ms,
                    "total_ms": round(restore_ms + res["wall_ms"], 2),
                    "outcomes": res["outcome_counts"],
                    "correct": hash_outputs(ws, DETERMINISTIC_OUTPUTS_ANDROID) == baseline,
                })
                shutil.rmtree(ws)

        out_json = out_dir / "abr02-android-raw.json"
        out_json.write_text(json.dumps({"environment": env_meta, "archive": meta_full, "rows": rows}, indent=2), encoding="utf-8")
        print(f"Wrote Android ABR-02 results to {out_json}", flush=True)
    finally:
        server.shutdown()
        shutil.rmtree(work_root, ignore_errors=True)


def main():
    parser = argparse.ArgumentParser(description="Run ABR-02 incremental project-state transfer spike")
    parser.add_argument("--fixture", choices=["jvm", "android"], default="jvm")
    parser.add_argument("--repetitions", type=int, default=5)
    parser.add_argument("--gradle-cmd", default=str(REPO_ROOT / "gradlew"))
    parser.add_argument("--output-dir", type=Path, default=REPO_ROOT / "benchmarks" / "results")
    args = parser.parse_args()
    if args.fixture == "android":
        run_android_spike(args.repetitions, args.output_dir, args.gradle_cmd)
    else:
        run_jvm_spike(args.repetitions, args.output_dir)


if __name__ == "__main__":
    main()
