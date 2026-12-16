import importlib.util
from pathlib import Path
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'update-homebrew.py'
TARGETS = (('darwin', 'arm64'), ('darwin', 'amd64'),
           ('linux', 'arm64'), ('linux', 'amd64'))


class FormulaUpdateTest(unittest.TestCase):
    def load(self):
        spec = importlib.util.spec_from_file_location('update_homebrew', SCRIPT)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def test_render_all_platforms_and_version(self):
        module = self.load()
        sums = '\n'.join(f'{str(i) * 64}  agent-build-reuse-{os}-{arch}'
                         for i, (os, arch) in enumerate(TARGETS, 1))
        formula = module.render('v0.4.0', sums)
        for i, (os, arch) in enumerate(TARGETS, 1):
            self.assertIn(f'/v0.4.0/agent-build-reuse-{os}-{arch}', formula)
            self.assertIn(f'sha256 "{str(i) * 64}"', formula)
        self.assertIn('version "0.4.0"', formula)
        self.assertIn('assert_match "agent-build-reuse v#{version}"', formula)
        self.assertIn('(bin/"agent-build-reuse").chmod 0755', formula)

    def test_reject_invalid_missing_and_duplicate_checksums(self):
        module = self.load()
        for sums in ('', 'bad  agent-build-reuse-darwin-arm64',
                     ('a' * 64 + '  agent-build-reuse-darwin-arm64\n') * 2):
            with self.subTest(sums=sums), self.assertRaises(ValueError):
                module.render('v0.4.0', sums)

    def test_reject_nonstable_versions(self):
        module = self.load()
        for tag in ('v0', 'v0.4.0-rc1', '../v0.4.0', 'v0.4.0\n'):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                module.render(tag, '')

    def test_failure_preserves_formula(self):
        import subprocess
        import sys
        with tempfile.TemporaryDirectory(dir=SCRIPT.parents[1]) as directory:
            root = Path(directory)
            (root / 'sums').write_text('invalid')
            (root / 'formula').write_text('original')
            result = subprocess.run([sys.executable, str(SCRIPT), 'v0.4.0',
                                     str(root / 'sums'), str(root / 'formula')],
                                    capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual((root / 'formula').read_text(), 'original')


if __name__ == '__main__':
    unittest.main()
