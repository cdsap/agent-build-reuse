#!/usr/bin/env python3
"""Measure same-path and moved-path builds; keep logs and summary in a new directory."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import time

FIXTURE = Path(__file__).resolve().parents[1] / 'benchmarks/fixtures/swift-relocation'


def command(system, root, mapped, explicit):
    mapping = f'{root}=/abr/source'
    if system == 'swiftpm':
        cmd = ['swift', 'build', '-v', '--disable-sandbox', '--cache-path', str(root / '.cache'),
               '--config-path', str(root / '.config'), '--security-path', str(root / '.security')]
        if mapped:
            cmd += ['-Xswiftc', '-debug-prefix-map', '-Xswiftc', mapping]
        return cmd
    cmd = ['xcodebuild', '-project', 'Relocation.xcodeproj', '-scheme', 'Relocation',
           '-configuration', 'Debug', '-destination', 'platform=macOS',
           '-derivedDataPath', str(root / '.derived'),
           f'CLANG_MODULE_CACHE_PATH={root}/.modules',
           f'SWIFT_MODULE_CACHE_PATH={root}/.modules',
           f'SWIFT_ENABLE_EXPLICIT_MODULES={explicit}', 'CODE_SIGNING_ALLOWED=NO']
    if mapped:
        cmd += [f'OTHER_SWIFT_FLAGS=$(inherited) -debug-prefix-map "{mapping}"']
    return cmd + ['build']


def run(output):
    output.mkdir(parents=True, exist_ok=False)
    rows = []
    for system in ('swiftpm', 'xcode'):
        for mapped in (False, True):
            for explicit in (('default',) if system == 'swiftpm' else ('NO', 'YES')):
                name = f'{system}-map-{mapped}-explicit-{explicit}'
                a, b = output / name / 'producer', output / name / 'consumer-longer-path'
                shutil.copytree(FIXTURE, a)
                for phase, root in (('cold', a), ('warm', a), ('relocated', b)):
                    if phase == 'relocated':
                        shutil.copytree(a, b, copy_function=shutil.copy2, symlinks=True,
                                        ignore=shutil.ignore_patterns('.modules', '.cache', '.config', '.security'))
                        shutil.rmtree(a)  # Do not let stale paths resolve to the producer.
                    before = {str(p.relative_to(root)): p.stat().st_mtime_ns for p in root.rglob('*.o')}
                    cmd = command(system, root, mapped, explicit)
                    start = time.monotonic()
                    env = dict(os.environ, CLANG_MODULE_CACHE_PATH=str(root / '.modules'),
                               SWIFTPM_MODULECACHE_OVERRIDE=str(root / '.modules'))
                    result = subprocess.run(cmd, cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
                    elapsed = round(time.monotonic() - start, 2)
                    (output / f'{name}-{phase}.log').write_text(result.stdout)
                    objects = list(root.rglob('*.o'))
                    changed = sum(before.get(str(p.relative_to(root))) != p.stat().st_mtime_ns for p in objects)
                    row = dict(system=system, mapped=mapped, explicit=explicit, phase=phase,
                               exit=result.returncode, seconds=elapsed, objects=len(objects), changed_objects=changed)
                    rows.append(row)
                    print(json.dumps(row), flush=True)
                    if result.returncode and phase != 'relocated':
                        raise RuntimeError(f'{name} {phase} failed; see logs')
    (output / 'summary.json').write_text(json.dumps(rows, indent=2) + '\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    run(parser.parse_args().output.resolve())
