#!/usr/bin/env python3
"""Controlled same-path Go/TypeScript smoke benchmark; no speedup threshold."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ecosystem", choices=("go", "node"), required=True)
    parser.add_argument("--cli", type=Path, required=True)
    parser.add_argument("--work-dir", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--tsc", default="tsc")
    args = parser.parse_args()
    cli = str(args.cli.resolve())
    fixture = Path(__file__).resolve().parents[1] / "fixtures/go-node" / args.ecosystem
    args.work_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="go-node-", dir=args.work_dir) as scratch:
        ws = Path(scratch) / "ws"
        shutil.copytree(fixture, ws)
        env = dict(os.environ, GOCACHE=str(ws / ".gocache"), GOTOOLCHAIN="local")

        def run(*command):
            result = subprocess.run(command, cwd=ws, env=env, text=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if result.returncode:
                raise RuntimeError(f"{command}: {result.stdout}")
            return result.stdout

        # This fixture repository is disposable, separate from the checkout.
        run("git", "init", "-q")
        run("git", "config", "user.name", "abr-bench")
        run("git", "config", "user.email", "abr-bench@example.com")
        (ws / ".gitignore").write_text(".gocache/\ndist/\n*.tsbuildinfo\n.agent-build-reuse/\ntests.json\n")
        run("git", "add", ".")
        run("git", "commit", "-qm", "Benchmark fixture")
        run(cli, args.ecosystem, "normalize-mtimes")
        rows = []

        def build(scenario, restore_ms=0, expected="42"):
            started = time.perf_counter()
            if args.ecosystem == "go":
                output = run("go", "test", "-json", "-count=1", "./...")
                (ws / "tests.json").write_text(output)
                actual = run("go", "run", ".").strip()
            else:
                output = run(args.tsc, "--build", "--verbose")
                actual = run("node", "dist/main.js").strip()
            build_ms = round((time.perf_counter() - started) * 1000, 3)
            if actual != expected:
                raise RuntimeError(f"{scenario}: output {actual!r}, expected {expected!r}")
            rows.append(dict(scenario=scenario, restoreMs=restore_ms,
                             buildMs=build_ms, totalMs=round(restore_ms + build_ms, 3)))
            print(f"{scenario}: {rows[-1]}", flush=True)
            print(output, flush=True)

        def clear_outputs():
            for name in (".gocache", "dist", "tsconfig.tsbuildinfo"):
                path = ws / name
                if path.is_dir():
                    shutil.rmtree(path)
                elif path.exists():
                    path.unlink()

        build("clean")
        build("warm")
        started = time.perf_counter()
        print(run(cli, "project-state", "capture", "--build-system", args.ecosystem,
                  "--auto-discover-" + args.ecosystem, "--publish-checkpoint",
                  "--bind-commit", "HEAD"), flush=True)
        capture_ms = round((time.perf_counter() - started) * 1000, 3)
        store_bytes = sum(p.stat().st_size for p in (ws / ".agent-build-reuse/store").rglob("*") if p.is_file())
        if args.ecosystem == "go":
            print(run(cli, "test-evidence", "capture", "--go-test-json", "tests.json"), flush=True)
            argv = run(cli, "test-evidence", "export-go-skip-args", "--package", "example.com/abr-bench").splitlines()
            if argv != ["-skip", "^(TestValue)$"]:
                raise RuntimeError(f"unexpected Go skip argv: {argv!r}")
            skipped = run("go", "test", "-json", "-count=1", *argv, ".")
            if any(json.loads(line).get("Action") == "run" for line in skipped.splitlines()):
                raise RuntimeError("Go skip args did not exclude TestValue")

        def restore(edited=False):
            clear_outputs()
            started = time.perf_counter()
            output = run(cli, "restore", "--build-system", args.ecosystem,
                         "--fallback-ancestors", "1" if edited else "0")
            restore_ms = round((time.perf_counter() - started) * 1000, 3)
            print(output, flush=True)
            if "restored=true" not in output:
                raise RuntimeError("checkpoint restore did not restore artifacts")
            if edited and "matchMode=ANCESTOR_FALLBACK" not in output:
                raise RuntimeError("edited build did not use ancestor checkpoint")
            return restore_ms

        build("restored", restore())
        source = ws / ("main.go" if args.ecosystem == "go" else "main.ts")
        source.write_text(source.read_text().replace("42", "43"))
        run("git", "add", source.name)
        run("git", "commit", "-qm", "Change observable output")
        build("edited", restore(edited=True), expected="43")
        result = dict(ecosystem=args.ecosystem, captureMs=capture_ms,
                      storeBytes=store_bytes, measurements=rows,
                      scope="same VM and path; fixture smoke benchmark; tool startup included")
        args.out.parent.mkdir(parents=True, exist_ok=True)
        args.out.write_text(json.dumps(result, indent=2) + "\n")
        if os.environ.get("GITHUB_STEP_SUMMARY"):
            with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
                summary.write(f"### {args.ecosystem} fixture benchmark\n\n")
                summary.write(f"Capture: {capture_ms} ms; stored: {store_bytes} bytes.\n\n")
                summary.write("| Scenario | Restore ms | Build and verify ms | Total ms |\n|---|---:|---:|---:|\n")
                for row in rows:
                    summary.write(f"| {row['scenario']} | {row['restoreMs']} | {row['buildMs']} | {row['totalMs']} |\n")


if __name__ == "__main__":
    main()
