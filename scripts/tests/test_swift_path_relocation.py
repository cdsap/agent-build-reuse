import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[1] / 'swift-path-relocation.py'
spec = importlib.util.spec_from_file_location('relocation', SCRIPT)
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)


class SwiftRelocationTest(unittest.TestCase):
    def test_commands_map_each_current_workspace_and_toggle_explicit_modules(self):
        for root in (Path('/producer'), Path('/consumer-longer')):
            command = probe.command('swiftpm', root, True, 'default')
            self.assertIn(f'{root}=/abr/source', command)
            self.assertNotIn('-debug-prefix-map', probe.command('swiftpm', root, False, 'default'))
            for explicit in ('YES', 'NO'):
                command = probe.command('xcode', root, True, explicit)
                self.assertIn(f'SWIFT_ENABLE_EXPLICIT_MODULES={explicit}', command)
                self.assertIn(f'OTHER_SWIFT_FLAGS=$(inherited) -debug-prefix-map "{root}=/abr/source"', command)

    def test_probe_removes_producer_preserves_mtime_and_records_failed_relocation(self):
        def fake_build(command, cwd, **kwargs):
            obj = cwd / 'fixture.o'
            if cwd.name == 'consumer-longer-path':
                self.assertFalse((cwd.parent / 'producer').exists())
                self.assertEqual(obj.stat().st_mtime_ns, 1000000000)
                return type('Result', (), {'returncode': 65, 'stdout': 'relocation failed'})()
            obj.write_bytes(b'object')
            os.utime(obj, ns=(1000000000, 1000000000))
            return type('Result', (), {'returncode': 0, 'stdout': 'built'})()

        with tempfile.TemporaryDirectory(dir=SCRIPT.parents[1]) as directory:
            output = Path(directory) / 'results'
            with patch.object(probe.subprocess, 'run', side_effect=fake_build), contextlib.redirect_stdout(io.StringIO()):
                probe.run(output)
            rows = json.loads((output / 'summary.json').read_text())
            self.assertEqual(len(rows), 18)
            moved = [row for row in rows if row['phase'] == 'relocated']
            self.assertEqual(len(moved), 6)
            self.assertTrue(all(row['exit'] == 65 for row in moved))
            self.assertTrue(all(row['changed_objects'] == 0 for row in moved))
            self.assertEqual(len(list(output.glob('*.log'))), 18)


if __name__ == '__main__':
    unittest.main()
