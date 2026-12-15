#!/usr/bin/env python3
"""Ten sequential commit-sized Kotlin changes; archive vs HTTP CAS session benchmark.

No Git metadata is written: commit-sized source states are identified by SHA-256.
The helper calls the same adapters as the CLI's transport and local-cas-dir flags.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import tempfile
import time

REPO = Path(__file__).resolve().parents[2]
VARIANTS = ('archive', 'cas', 'cas-local')


def create_project(root: Path, modules: int, files: int):
    root.mkdir(parents=True, exist_ok=True)
    (root / 'settings.gradle.kts').write_text(
        'pluginManagement { repositories { gradlePluginPortal(); mavenCentral() } }\n'
        'dependencyResolutionManagement { repositories { mavenCentral() } }\n'
        'rootProject.name = "multi-commit-session"\n' +
        '\n'.join(f'include(":module-{m}")' for m in range(modules)) + '\n')
    (root / 'build.gradle.kts').write_text('''import org.gradle.api.tasks.bundling.AbstractArchiveTask
plugins { kotlin("jvm") version "2.4.0" apply false }
subprojects {
    tasks.withType<AbstractArchiveTask>().configureEach {
        isPreserveFileTimestamps = false
        isReproducibleFileOrder = true
    }
}
''')
    (root / 'gradle.properties').write_text(
        'org.gradle.jvmargs=-Xmx1g\norg.gradle.workers.max=2\n'
        'kotlin.compiler.execution.strategy=in-process\n')
    for m in range(modules):
        module = root / f'module-{m}'
        src = module / 'src/main/kotlin/session'
        src.mkdir(parents=True)
        dependencies = f'dependencies {{ implementation(project(":module-{m-1}")) }}\n' if m else ''
        (module / 'build.gradle.kts').write_text(
            'plugins { kotlin("jvm") }\nkotlin { jvmToolchain(17) }\n' + dependencies)
        for f in range(files):
            (src / f'Value{f}.kt').write_text(
                f'package session.m{m}\nclass Value{f} {{\n' +
                ''.join(f'    fun value{i}(): String = "module-{m}-file-{f}-value-{i}"\n' for i in range(12)) +
                '}\n')


def edit_commit(root: Path, commit: int, modules: int, files: int) -> list[str]:
    edited = []
    for offset in range(1 + (commit - 1) % 3):
        module = (commit - 1 + offset) % modules
        file = ((commit - 1) // modules) % files
        path = root / f'module-{module}/src/main/kotlin/session/Value{file}.kt'
        # Private implementation edit changes bytecode without changing public ABI.
        content = path.read_text()
        content = content.replace('}\n', f'    private fun sessionEdit{commit}(): Int = {commit}\n}}\n')
        path.write_text(content)
        edited.append(path.relative_to(root).as_posix())
    return edited


def hashes(paths, root):
    return {p.relative_to(root).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest()
            for p in sorted(paths) if p.is_file()}


def source_hashes(root):
    return hashes(root.glob('module-*/src/main/kotlin/**/*.kt'), root)


def output_hashes(root):
    # Explicit captured roots avoid transient compiler state and timestamped JARs.
    return hashes(root.glob('module-*/build/classes/kotlin/main/**/*'), root)


def verify_outputs(root, expected):
    if not expected or output_hashes(root) != expected:
        raise RuntimeError('Restored content differs from captured class files')


def cross_commit_dedup(rows):
    # First capture has no prior commit; CLI counters count unique file digests,
    # excluding manifests and within-snapshot duplicate file references.
    uploaded = sum(r['uploaded_bytes'] for r in rows[1:])
    dedup = sum(r['dedup_bytes'] for r in rows[1:])
    return dedup / (uploaded + dedup) if uploaded + dedup else None


def clean_environment():
    # Allowlist only build/runtime settings. Never inherit cloud/ABR auth config.
    keys = ('PATH', 'JAVA_HOME', 'HOME', 'TMPDIR', 'SYSTEMROOT')
    return {key: os.environ[key] for key in keys if key in os.environ}


def run_command(command, cwd, env, log):
    with log.open('a') as output:
        subprocess.run(command, cwd=cwd, env=env, stdout=output,
                       stderr=subprocess.STDOUT, check=True)


class Transport:
    def __init__(self, binary, root, variant, env, stack):
        self.variant = variant
        self.process = stack.enter_context(subprocess.Popen(
            [str(binary), str(root)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            text=True, env=env))
        stack.callback(self.close)

    def close(self):
        self.process.stdin.close()
        try:
            self.process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait()

    def request(self, operation, workspace, paths, local_cache=None):
        req = dict(operation=operation, variant=self.variant,
                   workspace=str(workspace), paths=paths,
                   local_cache=str(local_cache) if local_cache else '')
        self.process.stdin.write(json.dumps(req) + '\n')
        self.process.stdin.flush()
        line = self.process.stdout.readline()
        if not line:
            raise RuntimeError('Transport helper exited before returning a result')
        result = json.loads(line)
        if result.get('error'):
            raise RuntimeError(result['error'])
        return result


def benchmark(args):
    # Refuse existing output directories; scratch and results are never destructive.
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=False)
    env = clean_environment()
    with tempfile.TemporaryDirectory(prefix='session-', dir=out) as tmp, ExitStack() as stack:
        scratch = Path(tmp)
        env['GOCACHE'] = str(scratch / 'go-cache')
        env['GRADLE_USER_HOME'] = str(args.gradle_user_home.resolve())
        project = scratch / 'producer'
        create_project(project, args.modules, args.files)
        binary = scratch / 'transport'
        run_command(['go', 'build', '-o', str(binary), './benchmarks/multi-commit-session'],
                    REPO / 'cli', env, out / 'build.log')
        transports = {v: Transport(binary, scratch / v / 'store', v, env, stack) for v in VARIANTS}
        paths = [f'module-{m}/build/classes/kotlin/main' for m in range(args.modules)]
        gradle = [str(REPO / 'gradlew'), '-p', str(project), 'classes', '--no-build-cache',
                  '--no-daemon', '--console=plain']
        if args.offline:
            gradle.append('--offline')
        run_command(gradle, project, env, out / 'build.log')  # Baseline build, not measured.
        rows = []
        for commit in range(1, 11):
            edited = edit_commit(project, commit, args.modules, args.files)
            start = time.perf_counter()
            run_command(gradle, project, env, out / 'build.log')
            build_ms = (time.perf_counter() - start) * 1000
            expected = output_hashes(project)
            # Rotate execution order to reduce systematic order/OS-cache bias.
            order = VARIANTS[(commit - 1) % 3:] + VARIANTS[:(commit - 1) % 3]
            for variant in order:
                transport = transports[variant]
                capture = transport.request('capture', project, paths)
                consumer = scratch / variant / 'consumer'
                cache = scratch / variant / 'local-cache' if variant == 'cas-local' else None
                restores = []
                for _ in range(2):
                    if consumer.exists():
                        shutil.rmtree(consumer)
                    consumer.mkdir(parents=True)
                    restored = transport.request('restore', consumer, paths, cache)
                    verify_outputs(consumer, expected)
                    restores.append(restored)
                prior = [r for r in rows if r['variant'] == variant]
                row = dict(commit=commit, edited=edited, variant=variant, build_ms=build_ms,
                           source_state=hashlib.sha256(json.dumps(source_hashes(project), sort_keys=True).encode()).hexdigest(),
                           capture=capture, restore=restores[0], warm_restore=restores[1],
                           cumulative_capture_ms=sum(r['capture']['duration_ms'] for r in prior) + capture['duration_ms'])
                rows.append(row)
                print(f"{commit:02d} {variant:9s} capture={capture['duration_ms']:.2f}ms "
                      f"store={capture['storage_bytes']}B restore={restores[0]['duration_ms']:.2f}ms "
                      f"repeat={restores[1]['duration_ms']:.2f}ms", flush=True)
        result = dict(schema_version=1, environment=dict(platform=platform.platform(),
                      python=platform.python_version(), measured_at=datetime.now(timezone.utc).isoformat(),
                      go=subprocess.run(['go', 'version'], env=env, capture_output=True, text=True, check=True).stdout.strip(),
                      modules=args.modules, files_per_module=args.files,
                      kotlin='2.4.0', gradle='9.7.1', backend='loopback HTTP, local filesystem',
                      java=subprocess.run(['java', '-version'], env=env, capture_output=True, text=True, check=True).stderr.strip(),
                      revision=subprocess.run(['git', 'rev-parse', 'HEAD'], cwd=REPO, capture_output=True, text=True, check=True).stdout.strip()),
                      rows=rows)
        (out / 'results.json').write_text(json.dumps(result, indent=2) + '\n')
        (out / 'report.md').write_text(render_report(result))


def render_report(result):
    lines = ['# Multi-commit session measurements', '',
             'Times are milliseconds; storage is logical bytes, including retained CAS manifests.', '',
             '| Commit | Variant | Capture | Cumulative capture | Store bytes | Restore | Repeat restore | Local cache bytes |',
             '|---|---|---:|---:|---:|---:|---:|---:|']
    for row in sorted(result['rows'], key=lambda r: (r['commit'], r['variant'])):
        lines.append(f"| {row['commit']} | {row['variant']} | {row['capture']['duration_ms']:.2f} | "
                     f"{row['cumulative_capture_ms']:.2f} | {row['capture']['storage_bytes']} | "
                     f"{row['restore']['duration_ms']:.2f} | {row['warm_restore']['duration_ms']:.2f} | "
                     f"{row['warm_restore']['local_cache_bytes']} |")
    lines += ['', 'Cross-commit byte deduplication (commits 2–10; excludes manifests):', '']
    for variant in VARIANTS[1:]:
        ratio = cross_commit_dedup([r['capture'] for r in result['rows'] if r['variant'] == variant])
        lines.append(f'- {variant}: {ratio:.2%}' if ratio is not None else f'- {variant}: n/a')
    return '\n'.join(lines) + '\n'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True, help='New results directory; must not exist')
    parser.add_argument('--modules', type=int, default=24)
    parser.add_argument('--files', type=int, default=16, help='Kotlin files per module')
    parser.add_argument('--gradle-user-home', type=Path, required=True,
                        help='Disposable Gradle home (may be preseeded with wrapper/dependency caches)')
    parser.add_argument('--offline', action='store_true')
    args = parser.parse_args()
    if args.modules < 3 or args.files < 1:
        parser.error('--modules must be >= 3 and --files must be >= 1')
    benchmark(args)


if __name__ == '__main__':
    main()
