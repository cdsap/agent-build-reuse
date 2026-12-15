import importlib.util
from pathlib import Path
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'run_multi_commit_session.py'
spec = importlib.util.spec_from_file_location('session', SCRIPT)
session = importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)


class SessionTest(unittest.TestCase):
    def test_ten_edits_are_cumulative_and_span_modules(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            session.create_project(root, modules=4, files=4)
            previous = session.source_hashes(root)
            states = set()
            for commit in range(1, 11):
                edited = session.edit_commit(root, commit, modules=4, files=4)
                current = session.source_hashes(root)
                changed = {p for p in current if current[p] != previous[p]}
                self.assertEqual(changed, set(edited))
                self.assertEqual(len(changed), 1 + (commit - 1) % 3)
                self.assertEqual(len({p.split('/')[0] for p in changed}), len(changed))
                states.add(tuple(sorted(current.items())))
                previous = current
            self.assertEqual(len(states), 10)

    def test_dedup_ratio_excludes_first_capture_and_weights_bytes(self):
        rows = [dict(uploaded_bytes=100, dedup_bytes=0),
                dict(uploaded_bytes=10, dedup_bytes=90),
                dict(uploaded_bytes=20, dedup_bytes=180)]
        self.assertAlmostEqual(session.cross_commit_dedup(rows), 0.9)
        self.assertIsNone(session.cross_commit_dedup(rows[:1]))

    def test_content_verification_rejects_missing_and_corrupt_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'module-0/build/classes/kotlin/main').mkdir(parents=True)
            target = root / 'module-0/build/classes/kotlin/main/A.class'
            target.write_bytes(b'compiled')
            expected = session.output_hashes(root)
            self.assertTrue(expected)
            target.write_bytes(b'corrupt')
            with self.assertRaisesRegex(RuntimeError, 'Restored content'):
                session.verify_outputs(root, expected)
            target.unlink()
            with self.assertRaises(RuntimeError):
                session.verify_outputs(root, expected)


if __name__ == '__main__':
    unittest.main()
