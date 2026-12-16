"""Exercise tag selection against a fake Git executable; never access a remote."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'update-action-tag.sh'


class ActionTagTest(unittest.TestCase):
    def run_tag(self, tag, tags, old='abc'):
        with tempfile.TemporaryDirectory(dir=SCRIPT.parents[1]) as directory:
            root = Path(directory)
            git = root / 'git'
            git.write_text('''#!/usr/bin/env python3
import os, sys
from pathlib import Path
args = sys.argv[1:]
with Path(os.environ['CALLS']).open('a') as file:
    file.write(' '.join(args) + '\\n')
if args[0] == 'tag': print(os.environ['TAGS'])
if args[0] == 'rev-parse': print('resolved-commit')
if args[0] == 'ls-remote' and os.environ['OLD']: print(os.environ['OLD'] + '\\trefs/tags/v0')
''')
            git.chmod(0o755)
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                       CALLS=str(root / 'calls'), TAGS='\n'.join(tags), OLD=old)
            result = subprocess.run(['bash', str(SCRIPT), tag], env=env, capture_output=True, text=True)
            calls = (root / 'calls').read_text() if (root / 'calls').exists() else ''
            return result, calls

    def test_stable_advances_to_peeled_commit_with_lease(self):
        result, calls = self.run_tag('v0.4.0', ['v0.3.1', 'v0.4.0', 'v0.5.0-rc1'])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('rev-parse refs/tags/v0.4.0^{commit}', calls)
        self.assertIn('push --force-with-lease=refs/tags/v0:abc origin resolved-commit:refs/tags/v0', calls)

    def test_old_release_cannot_roll_back(self):
        result, calls = self.run_tag('v0.4.0', ['v0.4.0', 'v0.10.0'])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn('push ', calls)

    def test_first_release_requires_missing_remote_tag(self):
        result, calls = self.run_tag('v0.4.0', ['v0.4.0'], old='')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('--force-with-lease=refs/tags/v0: origin', calls)

    def test_reject_floating_prerelease_and_other_major(self):
        for tag in ('v0', 'v0.5.0-rc1', 'v1.0.0'):
            with self.subTest(tag=tag):
                result, calls = self.run_tag(tag, [])
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(calls, '')


if __name__ == '__main__':
    unittest.main()
