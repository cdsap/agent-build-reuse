#!/usr/bin/env python3
"""ABR-13 Scale Benchmark Harness backed by cdsap/ProjectGenerator.

Generates realistic multi-module JVM or Android Gradle projects on-the-fly using
ProjectGenerator (v0.7.3) and benchmarks:
  - Variant A:         Cold fresh CI checkout (--no-build-cache)
  - Variant B:         Warm native HTTP Build Cache only (ABR primary MVP)
  - Variant C_no_kt:   OUTPUTS_ONLY excluding */build/kotlin + HTTP Build Cache
  - Variant C_with_kt: OUTPUTS_ONLY including */build/kotlin + HTTP Build Cache
  - Variant D_same:    Same-path INCREMENTAL_EXPERIMENTAL (outputs + .gradle history) + HTTP Cache
  - Variant E_same:    Same-path INCREMENTAL_EXPERIMENTAL (outputs + .gradle history), NO HTTP Cache
  - Variant D_diff:    Different-path INCREMENTAL_EXPERIMENTAL + HTTP Cache (path-sensitivity check)

Also measures:
  - Daemon-enabled producer iterations + explicit `./gradlew --stop` quiescence overhead
  - Archive size breakdown (`*/build/kotlin` vs rest of `build/` vs `.gradle/` history)
  - Post-edit +1 Kotlin source file incremental compilation via Kotlin Build Reports (FILE output)
  - Deterministic bytecode parity across all variants (timestamp-independent JAR/class hashing)
"""
from __future__ import annotations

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
import urllib.request
import zipfile
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent.parent
sys.path.insert(0, str(SCRIPT_DIR))
import http_cache_server  # noqa: E402

PROJECT_GENERATOR_VERSION = "0.7.3"
PROJECT_GENERATOR_URL = (
    f"https://github.com/cdsap/ProjectGenerator/releases/download/"
    f"v{PROJECT_GENERATOR_VERSION}/projectGenerator"
)

TASK_LINE_RE = re.compile(r"^> Task (:[A-Za-z0-9:_-]+)(?:\s+([A-Z-]+))?\s*$")
INCLUDE_RE = re.compile(r'include\s*\(\s*"(:[^"]+)"\s*\)')

BUILD_CACHE_INIT_SCRIPT = """\
beforeSettings { settings ->
    settings.buildCache {
        local {
            enabled = Boolean.parseBoolean(System.getProperty("abr.localCache", "false"))
        }
        def remoteUrl = System.getProperty("abr.remoteCacheUrl", "")
        if (remoteUrl) {
            remote(HttpBuildCache) {
                url = uri(remoteUrl)
                allowInsecureProtocol = true
                push = Boolean.parseBoolean(System.getProperty("abr.remoteCachePush", "false"))
            }
        }
    }
}
"""


def ensure_project_generator(explicit_path: str | None) -> Path:
    if explicit_path:
        p = Path(explicit_path).expanduser().resolve()
        if not p.is_file():
            raise FileNotFoundError(f"ProjectGenerator binary not found at {p}")
        return p

    cache_dir = Path.home() / ".cache" / "agent-build-reuse"
    cache_dir.mkdir(parents=True, exist_ok=True)
    binary = cache_dir / f"projectGenerator-{PROJECT_GENERATOR_VERSION}"
    if not binary.is_file():
        print(f"Downloading ProjectGenerator v{PROJECT_GENERATOR_VERSION}...", flush=True)
        tmp = binary.with_suffix(".tmp")
        urllib.request.urlretrieve(PROJECT_GENERATOR_URL, tmp)
        tmp.chmod(0o755)
        tmp.replace(binary)
    return binary


def resolve_java23_home() -> str | None:
    """ProjectGenerator v0.7.3 CLI and default generated projects target JDK 23+."""
    for env_key in ("PROJECT_GENERATOR_JAVA_HOME", "JAVA_HOME"):
        val = os.environ.get(env_key)
        if val and (Path(val) / "bin" / "java").is_file():
            if _java_major(Path(val) / "bin" / "java") >= 23:
                return val

    asdf_java = Path.home() / ".asdf" / "installs" / "java"
    if asdf_java.is_dir():
        for candidate in sorted(asdf_java.iterdir(), reverse=True):
            java_bin = candidate / "bin" / "java"
            if java_bin.is_file() and _java_major(java_bin) >= 23:
                return str(candidate)
    return None


def _java_major(java_bin: Path) -> int:
    try:
        proc = subprocess.run([str(java_bin), "-version"], capture_output=True, text=True)
        out = (proc.stderr or "") + (proc.stdout or "")
        m = re.search(r'version "(\d+)', out)
        return int(m.group(1)) if m else 0
    except Exception:
        return 0


def generate_project(
    pg_bin: Path,
    out_dir: Path,
    project_type: str,
    modules: int,
    shape: str,
    layers: int,
    classes_per_module: int,
    di: str,
    gradle_ver_flag: str,
    generate_unit_test: bool,
    versions_file: str | None,
    java_home: str | None,
) -> Path:
    if out_dir.exists():
        shutil.rmtree(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    cmd = [
        str(pg_bin),
        "generate-project",
        "--type", project_type,
        "--shape", shape,
        "--layers", str(layers),
        "--modules", str(modules),
        "--di", di,
        "--classes-module", str(classes_per_module),
        "--gradle", gradle_ver_flag,
        "--output-dir", str(out_dir),
    ]
    if generate_unit_test:
        cmd.append("--generate-unit-test")
    if versions_file:
        cmd.extend(["--versions-file", str(Path(versions_file).resolve())])

    env = os.environ.copy()
    if java_home:
        env["JAVA_HOME"] = java_home
        env["PATH"] = f"{java_home}/bin:{env.get('PATH', '')}"

    print(f"Generating project via ProjectGenerator: {' '.join(cmd)}", flush=True)
    proc = subprocess.run(cmd, env=env, text=True, capture_output=True)
    if proc.returncode != 0:
        raise RuntimeError(f"ProjectGenerator failed (exit {proc.returncode}):\n{proc.stdout}\n{proc.stderr}")
    return out_dir


def parse_module_dirs(project_dir: Path) -> list[str]:
    settings = (project_dir / "settings.gradle.kts").read_text(encoding="utf-8")
    dirs = []
    for match in INCLUDE_RE.finditer(settings):
        rel = match.group(1).lstrip(":").replace(":", "/")
        if (project_dir / rel).is_dir():
            dirs.append(rel)
    if (project_dir / "build-logic" / "convention").is_dir():
        dirs.append("build-logic/convention")
    return dirs


def find_editable_kotlin_file(project_dir: Path, module_dirs: list[str]) -> tuple[Path, str]:
    """Pick a deterministic source file in the first core module to simulate a +1 file edit."""
    ordered = sorted(module_dirs, key=lambda d: (0 if d.startswith("core/") else 1, d))
    for mod in ordered:
        src_root = project_dir / mod / "src" / "main" / "kotlin"
        if not src_root.is_dir():
            continue
        kt_files = sorted(src_root.rglob("*.kt"))
        for kt in kt_files:
            content = kt.read_text(encoding="utf-8")
            if "class " in content or "object " in content:
                return kt, content
    raise RuntimeError(f"No editable Kotlin file found under {project_dir}")


def apply_source_mutation(target: Path, original_content: str, tag: str, syntax_error: bool = False):
    if syntax_error:
        target.write_text(original_content + "\nfun abr13Broken( = }\n", encoding="utf-8")
    else:
        marker = f'\nprivate const val ABR13_MARKER: String = "{tag}"\n'
        target.write_text(original_content + marker, encoding="utf-8")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while chunk := f.read(16384):
            h.update(chunk)
    return "sha256:" + h.hexdigest()


def hash_jar_contents_deterministic(jar_path: Path) -> str:
    """Hash sorted entries inside a JAR/AAR/APK ignoring zip timestamps."""
    h = hashlib.sha256()
    with zipfile.ZipFile(jar_path, "r") as zf:
        for name in sorted(zf.namelist()):
            if name.endswith("/"):
                continue
            h.update(name.encode("utf-8"))
            h.update(b"\0")
            h.update(zf.read(name))
            h.update(b"\0")
    return "sha256:" + h.hexdigest()


def hash_semantic_outputs(project_dir: Path, module_dirs: list[str], project_type: str) -> dict[str, str]:
    result: dict[str, str] = {}
    for mod in sorted(module_dirs):
        if mod.startswith("build-logic/"):
            continue
        build_dir = project_dir / mod / "build"
        if not build_dir.is_dir():
            continue
        if project_type == "jvm":
            for jar in sorted((build_dir / "libs").glob("*.jar")) if (build_dir / "libs").is_dir() else []:
                rel = jar.relative_to(project_dir).as_posix()
                result[rel] = hash_jar_contents_deterministic(jar)
        else:
            # Android: hash deterministic compiled Kotlin/Java classes + packaged debug APK/AAR entries
            classes_root = build_dir / "intermediates" / "javac"
            tmp_kotlin = build_dir / "tmp" / "kotlin-classes"
            for root in (classes_root, tmp_kotlin):
                if root.is_dir():
                    for cls in sorted(root.rglob("*.class")):
                        rel = cls.relative_to(project_dir).as_posix()
                        result[rel] = sha256_file(cls)
    return result


def parse_task_outcomes(output: str) -> dict[str, str]:
    outcomes: dict[str, str] = {}
    for line in output.splitlines():
        m = TASK_LINE_RE.match(line.strip())
        if m:
            outcomes[m.group(1)] = m.group(2) or "EXECUTED"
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


def parse_kotlin_build_reports(reports_dir: Path) -> dict:
    """Parse Kotlin FILE build reports to verify true incremental compilation vs fallback."""
    if not reports_dir.is_dir():
        return {"report_files": 0, "incremental_runs": 0, "non_incremental_runs": 0, "non_incremental_reasons": [], "lines_analyzed": 0}

    files = sorted(reports_dir.glob("*.txt"))
    incremental_runs = 0
    non_incremental_runs = 0
    reasons: list[str] = []
    lines_analyzed = 0
    compile_task_lines: list[str] = []

    for rf in files:
        if rf.name.startswith("build-logic-"):
            continue
        text = rf.read_text(encoding="utf-8", errors="replace")
        for line in text.splitlines():
            s = line.strip()
            if s.startswith("Incremental compilation in"):
                incremental_runs += 1
            if "Non-incremental compilation" in s or "Rebuild reason" in s or "Non-incremental" in s:
                non_incremental_runs += 1
                reasons.append(s)
            m_lines = re.search(r"Number of lines analyzed:\s*(\d+)", s)
            if m_lines:
                lines_analyzed += int(m_lines.group(1))
            if "compileKotlin" in s and ("finished in" in s or "|" in s):
                compile_task_lines.append(s)

    return {
        "report_files": len(files),
        "incremental_runs": incremental_runs,
        "non_incremental_runs": non_incremental_runs,
        "non_incremental_reasons": reasons[:10],
        "lines_analyzed": lines_analyzed,
        "compile_task_summary": compile_task_lines[:15],
    }


def run_gradle(
    project_dir: Path,
    tasks: list[str],
    gradle_user_home: Path,
    init_script: Path,
    java_home: str | None,
    use_daemon: bool = False,
    enable_build_cache: bool = True,
    extra_args: list[str] | None = None,
    allow_failure: bool = False,
    capture_kotlin_reports: bool = False,
) -> dict:
    gradlew = project_dir / "gradlew"
    reports_dir = project_dir / "build" / "abr13-kotlin-reports"
    if reports_dir.exists():
        shutil.rmtree(reports_dir)

    env = os.environ.copy()
    env["GRADLE_USER_HOME"] = str(gradle_user_home)
    if java_home:
        env["JAVA_HOME"] = java_home
        env["PATH"] = f"{java_home}/bin:{env.get('PATH', '')}"

    cmd = [
        str(gradlew),
        "-p", str(project_dir),
        *tasks,
        "--init-script", str(init_script),
        "--no-configuration-cache",
        "-Dorg.gradle.unsafe.isolated-projects=false",
        "--console=plain",
        "--daemon" if use_daemon else "--no-daemon",
        "--build-cache" if enable_build_cache else "--no-build-cache",
    ]
    if capture_kotlin_reports:
        reports_dir.mkdir(parents=True, exist_ok=True)
        cmd.extend([
            "-Pkotlin.build.report.output=FILE",
            f"-Pkotlin.build.report.file.output_dir={reports_dir}",
        ])
    if extra_args:
        cmd.extend(extra_args)

    t0 = time.perf_counter()
    proc = subprocess.run(cmd, env=env, text=True, capture_output=True)
    elapsed_ms = (time.perf_counter() - t0) * 1000.0
    combined = proc.stdout + "\n" + proc.stderr

    if proc.returncode != 0 and not allow_failure:
        raise RuntimeError(
            f"Gradle failed (exit {proc.returncode}) in {project_dir}:\n"
            f"CMD: {' '.join(cmd)}\n{combined[-4000:]}"
        )

    outcomes = parse_task_outcomes(combined)
    kotlin_report = parse_kotlin_build_reports(reports_dir) if capture_kotlin_reports else None
    return {
        "exit_code": proc.returncode,
        "wall_ms": round(elapsed_ms, 2),
        "outcome_counts": summarize_outcomes(outcomes),
        "task_count": len(outcomes),
        "kotlin_report": kotlin_report,
    }


def stop_gradle_daemons(project_dir: Path, gradle_user_home: Path, java_home: str | None) -> float:
    gradlew = project_dir / "gradlew"
    env = os.environ.copy()
    env["GRADLE_USER_HOME"] = str(gradle_user_home)
    if java_home:
        env["JAVA_HOME"] = java_home
        env["PATH"] = f"{java_home}/bin:{env.get('PATH', '')}"
    t0 = time.perf_counter()
    subprocess.run([str(gradlew), "-p", str(project_dir), "--stop"], env=env, capture_output=True, text=True)
    return round((time.perf_counter() - t0) * 1000.0, 2)


def detect_gradle_version_dir(dot_gradle: Path) -> str:
    for child in sorted(dot_gradle.iterdir()):
        if child.is_dir() and re.match(r"^\d+\.\d+", child.name):
            return child.name
    raise RuntimeError(f"No versioned .gradle/<version> found in {dot_gradle}")


def archive_state(
    project_dir: Path,
    module_dirs: list[str],
    archive_path: Path,
    include_kotlin_ic: bool,
    include_history: bool,
    metadata: dict,
) -> dict:
    t0 = time.perf_counter()
    file_count = 0
    uncompressed_bytes = 0
    kotlin_ic_bytes = 0
    other_output_bytes = 0
    history_bytes = 0

    roots: list[tuple[str, bool]] = []
    for mod in module_dirs:
        roots.append((f"{mod}/build", False))

    if include_history:
        gver = detect_gradle_version_dir(project_dir / ".gradle")
        for rel in (
            f".gradle/{gver}/executionHistory",
            f".gradle/{gver}/fileHashes",
            f".gradle/{gver}/fileChanges",
            f".gradle/{gver}/checksums",
            ".gradle/buildOutputCleanup",
        ):
            roots.append((rel, True))
        bl_dot_gradle = project_dir / "build-logic" / ".gradle"
        if bl_dot_gradle.is_dir():
            bl_ver = detect_gradle_version_dir(bl_dot_gradle)
            for rel in (
                f"build-logic/.gradle/{bl_ver}/executionHistory",
                f"build-logic/.gradle/{bl_ver}/fileHashes",
                f"build-logic/.gradle/{bl_ver}/fileChanges",
                f"build-logic/.gradle/{bl_ver}/checksums",
                "build-logic/.gradle/buildOutputCleanup",
            ):
                roots.append((rel, True))

    archive_path.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(archive_path, "w:gz", compresslevel=6) as tar:
        for rel_root, is_history in roots:
            root_path = project_dir / rel_root
            if not root_path.exists():
                continue
            if root_path.is_dir():
                tar.add(root_path, arcname=root_path.relative_to(project_dir).as_posix(), recursive=False)
            for path in sorted(root_path.rglob("*")):
                arcname = path.relative_to(project_dir).as_posix()
                # Skip benchmark kotlin-report outputs and Gradle problems reports
                if "/abr13-kotlin-reports" in arcname or "/reports/problems" in arcname:
                    continue
                if not include_kotlin_ic and not is_history and ("/build/kotlin/" in arcname or arcname.endswith("/build/kotlin")):
                    continue
                if path.is_dir():
                    tar.add(path, arcname=arcname, recursive=False)
                    continue
                if not path.is_file():
                    continue
                if path.name == "gc.properties":
                    continue
                if path.name.endswith(".lock") and not is_history:
                    continue
                tar.add(path, arcname=arcname, recursive=False)
                sz = path.stat().st_size
                file_count += 1
                uncompressed_bytes += sz
                if is_history:
                    history_bytes += sz
                elif "/build/kotlin/" in arcname:
                    kotlin_ic_bytes += sz
                else:
                    other_output_bytes += sz

    pack_ms = round((time.perf_counter() - t0) * 1000.0, 2)
    compressed_bytes = archive_path.stat().st_size
    return {
        **metadata,
        "archive": archive_path.name,
        "digest": sha256_file(archive_path),
        "file_count": file_count,
        "uncompressed_bytes": uncompressed_bytes,
        "compressed_bytes": compressed_bytes,
        "kotlin_ic_bytes": kotlin_ic_bytes,
        "other_output_bytes": other_output_bytes,
        "history_bytes": history_bytes,
        "pack_ms": pack_ms,
    }


def restore_archive(archive_path: Path, meta: dict, target_dir: Path) -> float:
    t0 = time.perf_counter()
    if sha256_file(archive_path) != meta["digest"]:
        raise RuntimeError(f"Archive digest mismatch for {archive_path}")
    with tarfile.open(archive_path, "r:gz") as tar:
        for member in tar.getmembers():
            if member.islnk() or member.issym() or member.isdev():
                raise RuntimeError(f"Unsafe tar member: {member.name}")
            if member.name.startswith("/") or ".." in Path(member.name).parts:
                raise RuntimeError(f"Traversal tar member: {member.name}")
            dest = (target_dir / member.name).resolve()
            if not str(dest).startswith(str(target_dir.resolve())):
                raise RuntimeError(f"Escaping tar member: {member.name}")
            if member.isdir():
                dest.mkdir(parents=True, exist_ok=True)
            elif member.isfile():
                dest.parent.mkdir(parents=True, exist_ok=True)
                with tar.extractfile(member) as src, dest.open("wb") as dst:
                    shutil.copyfileobj(src, dst)
    return round((time.perf_counter() - t0) * 1000.0, 2)


def copy_clean_project(template_dir: Path, dest: Path):
    if dest.exists():
        shutil.rmtree(dest)
    shutil.copytree(
        template_dir,
        dest,
        ignore=shutil.ignore_patterns(".gradle", "build", ".idea"),
    )


def render_markdown_report(raw: dict, out_path: Path):
    cfg = raw["config"]
    archives = raw["archives"]
    prod = raw["producer"]
    summary = raw["summary"]

    b_med = summary["B"]["median_total_ms"]
    d_same_med = summary["D_same"]["median_total_ms"]
    d_diff_med = summary["D_diff"]["median_total_ms"]
    c_no_kt_med = summary["C_no_kt"]["median_total_ms"]
    c_with_kt_med = summary["C_with_kt"]["median_total_ms"]
    a_med = summary["A"]["median_total_ms"]

    pct_b_vs_a = ((a_med - b_med) / a_med) * 100.0 if a_med else 0.0
    pct_d_vs_b = ((b_med - d_same_med) / b_med) * 100.0 if b_med else 0.0
    pct_d_vs_a = ((a_med - d_same_med) / a_med) * 100.0 if a_med else 0.0
    pct_ddiff_vs_b = ((b_med - d_diff_med) / b_med) * 100.0 if b_med else 0.0

    full_uncomp = archives["outputs_and_history"]["uncompressed_bytes"]
    kt_bytes = archives["outputs_and_history"]["kotlin_ic_bytes"]
    kt_share = (kt_bytes / full_uncomp * 100.0) if full_uncomp else 0.0

    no_kt_comp = archives["outputs_only_no_kotlin"]["compressed_bytes"]
    with_kt_comp = archives["outputs_only_with_kotlin"]["compressed_bytes"]
    kt_trim_pct = ((with_kt_comp - no_kt_comp) / with_kt_comp * 100.0) if with_kt_comp else 0.0

    lines = [
        f"# ABR-13 ProjectGenerator Scale Benchmark ({cfg['type'].upper()}, {cfg['modules']} modules, {cfg['shape']})",
        "",
        "## 1. Configuration & Environment",
        f"- **ProjectGenerator:** `v{PROJECT_GENERATOR_VERSION}` (`--type {cfg['type']} --shape {cfg['shape']} --layers {cfg['layers']} --modules {cfg['modules']} --classes-module {cfg['classes_per_module']} --di {cfg['di']}`)",
        f"- **Gradle:** `{cfg['gradle_version']}` (`--no-daemon --no-configuration-cache` on fresh CI consumers)",
        f"- **Tasks:** `{' '.join(cfg['tasks'])}`",
        f"- **Host:** `{cfg['os_name']} / {cfg['os_arch']}` | **Java:** `{cfg['java_version']}`",
        f"- **Measured repetitions:** `{cfg['repetitions']}`",
        "",
        "## 2. Producer Workflow & Archive Breakdown",
        f"- **Producer daemon mode:** `{cfg['producer_daemon']}` (iter1: `{prod['iter1']['wall_ms']} ms`, iter2 broken: exit `{prod['iter2_broken']['exit_code']}`, iter3 final: `{prod['iter3_final']['wall_ms']} ms`, quiesce `--stop`: `{prod['quiesce_ms']} ms`)",
        f"- **Native HTTP cache seed:** `{raw['http_seed'].get('put_count', raw['http_seed'].get('puts', 0))}` PUTs, `{raw['http_seed']['put_bytes']:,}` bytes (`{raw['http_seed']['wall_ms']} ms`)",
        "",
        "| Archive Profile | Files | Uncompressed | Compressed (`.tar.gz`) | `*/build/kotlin` | `.gradle` History | Pack (ms) |",
        "|---|---:|---:|---:|---:|---:|---:|",
    ]
    for label, key in (
        ("`OUTPUTS_ONLY` (no `build/kotlin`)", "outputs_only_no_kotlin"),
        ("`OUTPUTS_ONLY` (with `build/kotlin`)", "outputs_only_with_kotlin"),
        ("`INCREMENTAL_EXPERIMENTAL` (outputs + history)", "outputs_and_history"),
    ):
        a = archives[key]
        lines.append(
            f"| {label} | {a['file_count']} | {a['uncompressed_bytes']:,} B | {a['compressed_bytes']:,} B | "
            f"{a['kotlin_ic_bytes']:,} B | {a['history_bytes']:,} B | {a['pack_ms']} |"
        )

    lines.extend([
        "",
        f"- `*/build/kotlin` share of `outputs_and_history`: **{kt_share:.1f}%** uncompressed; excluding `*/build/kotlin` from `OUTPUTS_ONLY` shrinks compressed archive size by **{kt_trim_pct:.1f}%** (`{with_kt_comp:,} B` → `{no_kt_comp:,} B`).",
        "",
        "## 3. Consumer Benchmark Results (Median of Repetitions)",
        "",
        "| Variant | Path Mode | Median Total (ms) | Range (ms) | Restore (ms) | Post-Edit +1 (ms) | HTTP Hits | Outcomes (`EX/UTD/FC`) | Kotlin IC (`inc/non-inc`, lines) | Parity |",
        "|---|---|---:|---:|---:|---:|---:|---|---|---|",
    ])
    for vkey in ("A", "B", "C_no_kt", "C_with_kt", "D_same", "E_same", "D_diff"):
        s = summary[vkey]
        oc = s["sample_outcomes"]
        kr = s["sample_edit_kotlin_report"] or {}
        ic_str = f"{kr.get('incremental_runs', 0)}/{kr.get('non_incremental_runs', 0)}, {kr.get('lines_analyzed', 0)}L"
        lines.append(
            f"| **{vkey}** | `{s['path_mode']}` | {s['median_total_ms']:.1f} | "
            f"{s['min_total_ms']:.0f}–{s['max_total_ms']:.0f} | {s['median_restore_ms']:.1f} | "
            f"{s['median_edit_ms']:.1f} | {s['sample_http_hits']} | "
            f"`EX={oc['EXECUTED']}, UTD={oc['UP-TO-DATE']}, FC={oc['FROM-CACHE']}` | "
            f"`{ic_str}` | {'PASS' if s['all_correct'] else 'FAIL'} |"
        )

    lines.extend([
        "",
        "## 4. Key Takeaways",
        f"- **Warm Native HTTP Cache (`B`) vs Cold (`A`):** `{b_med:.1f} ms` vs `{a_med:.1f} ms` (**+{pct_b_vs_a:.1f}%** faster).",
        f"- **Same-Path History + HTTP Cache (`D_same`) vs Warm HTTP Cache (`B`):** `{d_same_med:.1f} ms` vs `{b_med:.1f} ms` (**{pct_d_vs_b:+.1f}%** vs `B`, **{pct_d_vs_a:+.1f}%** vs Cold `A`).",
        f"- **Different-Path History (`D_diff`) vs Warm HTTP Cache (`B`):** `{d_diff_med:.1f} ms` vs `{b_med:.1f} ms` (**{pct_ddiff_vs_b:+.1f}%**; path-sensitive history misses and falls back to HTTP cache).",
        f"- **Trimmed `OUTPUTS_ONLY` (`C_no_kt`) vs Full `OUTPUTS_ONLY` (`C_with_kt`):** `{c_no_kt_med:.1f} ms` vs `{c_with_kt_med:.1f} ms` (post-edit: `{summary['C_no_kt']['median_edit_ms']:.1f} ms` vs `{summary['C_with_kt']['median_edit_ms']:.1f} ms`).",
        "",
    ])
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text("\n".join(lines), encoding="utf-8")


def run_benchmark(args):
    pg_bin = ensure_project_generator(args.project_generator)
    java_home = resolve_java23_home()
    if not java_home:
        print("WARNING: JDK 23+ not auto-detected; relying on PATH java", flush=True)

    work_root = Path(tempfile.mkdtemp(prefix=f"abr13-pg-{args.type}-"))
    print(f"Working directory: {work_root}", flush=True)

    init_script = work_root / "abr-build-cache.init.gradle"
    init_script.write_text(BUILD_CACHE_INIT_SCRIPT, encoding="utf-8")

    template_dir = work_root / "template"
    generate_project(
        pg_bin=pg_bin,
        out_dir=template_dir,
        project_type=args.type,
        modules=args.modules,
        shape=args.shape,
        layers=args.layers,
        classes_per_module=args.classes_module,
        di=args.di,
        gradle_ver_flag=args.gradle,
        generate_unit_test=args.generate_unit_test,
        versions_file=args.versions_file,
        java_home=java_home,
    )
    module_dirs = parse_module_dirs(template_dir)
    edit_rel_path, orig_src = find_editable_kotlin_file(template_dir, module_dirs)
    edit_rel = edit_rel_path.relative_to(template_dir)
    print(f"Discovered {len(module_dirs)} modules (incl. build-logic); edit target: {edit_rel}", flush=True)

    tasks = args.tasks.split(",") if args.tasks else (
        ["assemble"] if args.type == "jvm" else [":app:app:assembleDebug"]
    )
    shared_gradle_home = Path(os.environ.get("GRADLE_USER_HOME", str(Path.home() / ".gradle")))

    cache_storage = work_root / "http-cache"
    server, cache_state = http_cache_server.start_server(cache_storage, "127.0.0.1", 0)
    cache_url = f"http://127.0.0.1:{server.server_address[1]}/cache/"

    try:
        # 1. Warmup & seed HTTP cache for final source state
        seed_ws = work_root / "seed-ws"
        copy_clean_project(template_dir, seed_ws)
        apply_source_mutation(seed_ws / edit_rel, orig_src, "v1-final")
        cache_state.reset_stats()
        print(f"Seeding native HTTP Build Cache ({tasks})...", flush=True)
        seed_res = run_gradle(
            seed_ws,
            tasks,
            shared_gradle_home,
            init_script,
            java_home,
            use_daemon=False,
            enable_build_cache=True,
            extra_args=[
                "-Dabr.localCache=false",
                f"-Dabr.remoteCacheUrl={cache_url}",
                "-Dabr.remoteCachePush=true",
            ],
        )
        seed_stats = cache_state.snapshot_stats()
        gradle_ver = detect_gradle_version_dir(seed_ws / ".gradle")
        baseline_final_hashes = hash_semantic_outputs(seed_ws, module_dirs, args.type)
        shutil.rmtree(seed_ws)
        print(f"Seeded HTTP cache: {seed_stats} in {seed_res['wall_ms']} ms (outputs hashed: {len(baseline_final_hashes)})", flush=True)

        java_cmd = str(Path(java_home) / "bin" / "java") if java_home else "java"
        jproc = subprocess.run([java_cmd, "-version"], capture_output=True, text=True)
        java_ver_line = ((jproc.stderr or jproc.stdout).splitlines() or ["unknown"])[0]

        # 2. Producer workflow (3 iterations: valid -> broken -> final valid -> quiesce)
        same_ws = work_root / "workspace-same"
        diff_ws = work_root / "workspace-different-path"
        copy_clean_project(template_dir, same_ws)

        print("Producer iter1 (valid)...", flush=True)
        apply_source_mutation(same_ws / edit_rel, orig_src, "v1-iter1")
        prod_i1 = run_gradle(same_ws, tasks, shared_gradle_home, init_script, java_home, use_daemon=args.producer_daemon, enable_build_cache=False)

        print("Producer iter2 (broken)...", flush=True)
        apply_source_mutation(same_ws / edit_rel, orig_src, "v1-iter2-broken", syntax_error=True)
        prod_i2 = run_gradle(same_ws, tasks, shared_gradle_home, init_script, java_home, use_daemon=args.producer_daemon, enable_build_cache=False, allow_failure=True)
        assert prod_i2["exit_code"] != 0, "Expected broken iteration to fail"

        print("Producer iter3 (final valid)...", flush=True)
        apply_source_mutation(same_ws / edit_rel, orig_src, "v1-final")
        prod_i3 = run_gradle(same_ws, tasks, shared_gradle_home, init_script, java_home, use_daemon=args.producer_daemon, enable_build_cache=False)

        quiesce_ms = stop_gradle_daemons(same_ws, shared_gradle_home, java_home) if args.producer_daemon else 0.0
        print(f"Producer finished (iter3={prod_i3['wall_ms']} ms, quiesce={quiesce_ms} ms)", flush=True)

        archives_dir = work_root / "archives"
        base_meta = {"gradle_version": gradle_ver, "workspace_path": str(same_ws)}
        meta_no_kt = archive_state(same_ws, module_dirs, archives_dir / "outputs-no-kt.tar.gz", include_kotlin_ic=False, include_history=False, metadata=base_meta)
        meta_with_kt = archive_state(same_ws, module_dirs, archives_dir / "outputs-with-kt.tar.gz", include_kotlin_ic=True, include_history=False, metadata=base_meta)
        meta_full = archive_state(same_ws, module_dirs, archives_dir / "outputs-and-history.tar.gz", include_kotlin_ic=True, include_history=True, metadata=base_meta)

        # Compute clean post-edit baseline hashes
        apply_source_mutation(same_ws / edit_rel, orig_src, "v2-post-edit")
        run_gradle(same_ws, tasks, shared_gradle_home, init_script, java_home, use_daemon=False, enable_build_cache=False)
        baseline_edit_hashes = hash_semantic_outputs(same_ws, module_dirs, args.type)
        shutil.rmtree(same_ws)

        # 3. Consumer variants
        variant_specs = [
            ("A", "same-path", None, False),
            ("B", "same-path", None, True),
            ("C_no_kt", "same-path", (archives_dir / "outputs-no-kt.tar.gz", meta_no_kt), True),
            ("C_with_kt", "same-path", (archives_dir / "outputs-with-kt.tar.gz", meta_with_kt), True),
            ("D_same", "same-path", (archives_dir / "outputs-and-history.tar.gz", meta_full), True),
            ("E_same", "same-path", (archives_dir / "outputs-and-history.tar.gz", meta_full), False),
            ("D_diff", "diff-path", (archives_dir / "outputs-and-history.tar.gz", meta_full), True),
        ]

        runs_by_variant: dict[str, list[dict]] = {v[0]: [] for v in variant_specs}
        for vkey, path_mode, archive_spec, use_http in variant_specs:
            target_ws = same_ws if path_mode == "same-path" else diff_ws
            for rep in range(1, args.repetitions + 1):
                print(f"Running {vkey} ({path_mode}) rep {rep}/{args.repetitions}...", flush=True)
                copy_clean_project(template_dir, target_ws)
                apply_source_mutation(target_ws / edit_rel, orig_src, "v1-final")

                restore_ms = 0.0
                if archive_spec is not None:
                    restore_ms = restore_archive(archive_spec[0], archive_spec[1], target_ws)

                cache_state.reset_stats()
                extra = []
                if use_http:
                    extra = [
                        "-Dabr.localCache=false",
                        f"-Dabr.remoteCacheUrl={cache_url}",
                        "-Dabr.remoteCachePush=false",
                    ]
                ident_res = run_gradle(
                    target_ws,
                    tasks,
                    shared_gradle_home,
                    init_script,
                    java_home,
                    use_daemon=False,
                    enable_build_cache=use_http,
                    extra_args=extra,
                )
                http_stats = cache_state.snapshot_stats()
                ident_hashes = hash_semantic_outputs(target_ws, module_dirs, args.type)
                ident_ok = ident_hashes == baseline_final_hashes

                # Post-edit +1 Kotlin file build with Kotlin IC build report capture
                apply_source_mutation(target_ws / edit_rel, orig_src, "v2-post-edit")
                edit_res = run_gradle(
                    target_ws,
                    tasks,
                    shared_gradle_home,
                    init_script,
                    java_home,
                    use_daemon=False,
                    enable_build_cache=use_http,
                    extra_args=extra,
                    capture_kotlin_reports=True,
                )
                edit_hashes = hash_semantic_outputs(target_ws, module_dirs, args.type)
                edit_ok = edit_hashes == baseline_edit_hashes

                runs_by_variant[vkey].append({
                    "rep": rep,
                    "restore_ms": restore_ms,
                    "gradle_ms": ident_res["wall_ms"],
                    "total_ms": round(restore_ms + ident_res["wall_ms"], 2),
                    "edit_ms": edit_res["wall_ms"],
                    "http_hits": http_stats["get_hits"],
                    "outcome_counts": ident_res["outcome_counts"],
                    "edit_outcome_counts": edit_res["outcome_counts"],
                    "edit_kotlin_report": edit_res["kotlin_report"],
                    "ident_correct": ident_ok,
                    "edit_correct": edit_ok,
                })
                shutil.rmtree(target_ws)

        summary: dict[str, dict] = {}
        for vkey, path_mode, _, _ in variant_specs:
            rows = runs_by_variant[vkey]
            totals = [r["total_ms"] for r in rows]
            restores = [r["restore_ms"] for r in rows]
            edits = [r["edit_ms"] for r in rows]
            summary[vkey] = {
                "path_mode": path_mode,
                "n": len(rows),
                "median_total_ms": round(statistics.median(totals), 2),
                "min_total_ms": round(min(totals), 2),
                "max_total_ms": round(max(totals), 2),
                "median_restore_ms": round(statistics.median(restores), 2),
                "median_edit_ms": round(statistics.median(edits), 2),
                "sample_http_hits": rows[0]["http_hits"],
                "sample_outcomes": rows[0]["outcome_counts"],
                "sample_edit_kotlin_report": rows[0]["edit_kotlin_report"],
                "all_correct": all(r["ident_correct"] and r["edit_correct"] for r in rows),
            }

        raw_out = {
            "config": {
                "type": args.type,
                "modules": args.modules,
                "shape": args.shape,
                "layers": args.layers,
                "classes_per_module": args.classes_module,
                "di": args.di,
                "gradle_flag": args.gradle,
                "gradle_version": gradle_ver,
                "tasks": tasks,
                "repetitions": args.repetitions,
                "producer_daemon": args.producer_daemon,
                "os_name": platform.system(),
                "os_arch": platform.machine(),
                "java_version": java_ver_line,
            },
            "http_seed": {**seed_stats, "wall_ms": seed_res["wall_ms"]},
            "producer": {
                "iter1": prod_i1,
                "iter2_broken": prod_i2,
                "iter3_final": prod_i3,
                "quiesce_ms": quiesce_ms,
            },
            "archives": {
                "outputs_only_no_kotlin": meta_no_kt,
                "outputs_only_with_kotlin": meta_with_kt,
                "outputs_and_history": meta_full,
            },
            "runs": runs_by_variant,
            "summary": summary,
        }

        out_dir = Path(args.out_dir).resolve()
        out_dir.mkdir(parents=True, exist_ok=True)
        prefix = f"abr13-pg-{args.type}-{args.modules}m"
        raw_path = out_dir / f"{prefix}-raw.json"
        csv_path = out_dir / f"{prefix}-summary.csv"
        md_path = out_dir / f"{prefix}-report.md"

        raw_path.write_text(json.dumps(raw_out, indent=2), encoding="utf-8")
        with csv_path.open("w", newline="", encoding="utf-8") as cf:
            writer = csv.writer(cf)
            writer.writerow([
                "variant", "path_mode", "n", "median_total_ms", "min_total_ms", "max_total_ms",
                "median_restore_ms", "median_edit_ms", "http_hits", "executed", "up_to_date",
                "from_cache", "kotlin_inc_runs", "kotlin_non_inc_runs", "kotlin_lines_analyzed", "all_correct",
            ])
            for vkey, s in summary.items():
                oc = s["sample_outcomes"]
                kr = s["sample_edit_kotlin_report"] or {}
                writer.writerow([
                    vkey, s["path_mode"], s["n"], s["median_total_ms"], s["min_total_ms"], s["max_total_ms"],
                    s["median_restore_ms"], s["median_edit_ms"], s["sample_http_hits"],
                    oc["EXECUTED"], oc["UP-TO-DATE"], oc["FROM-CACHE"],
                    kr.get("incremental_runs", 0), kr.get("non_incremental_runs", 0),
                    kr.get("lines_analyzed", 0), s["all_correct"],
                ])
        render_markdown_report(raw_out, md_path)
        print(f"\nWrote:\n  {raw_path}\n  {csv_path}\n  {md_path}", flush=True)
    finally:
        server.shutdown()
        server.server_close()
        shutil.rmtree(work_root, ignore_errors=True)


def main():
    parser = argparse.ArgumentParser(description="ABR-13 ProjectGenerator scale benchmark harness")
    parser.add_argument("--type", choices=("jvm", "android"), default="jvm")
    parser.add_argument("--modules", type=int, default=25)
    parser.add_argument("--shape", default="rhombus")
    parser.add_argument("--layers", type=int, default=4)
    parser.add_argument("--classes-module", type=int, default=15)
    parser.add_argument("--di", choices=("none", "hilt", "metro"), default="none")
    parser.add_argument("--gradle", default="gradle_9_7_1")
    parser.add_argument("--generate-unit-test", action="store_true")
    parser.add_argument("--versions-file", default=None)
    parser.add_argument("--tasks", default=None, help="Comma-separated Gradle tasks")
    parser.add_argument("--repetitions", type=int, default=3)
    parser.add_argument("--producer-daemon", action="store_true", default=True)
    parser.add_argument("--no-producer-daemon", dest="producer_daemon", action="store_false")
    parser.add_argument("--project-generator", default=None, help="Path to ProjectGenerator binary")
    parser.add_argument("--out-dir", default=str(REPO_ROOT / "benchmarks" / "results"))
    args = parser.parse_args()
    run_benchmark(args)


if __name__ == "__main__":
    main()
