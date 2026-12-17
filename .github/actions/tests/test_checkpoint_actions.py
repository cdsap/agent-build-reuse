"""Exercise composite Action shell blocks without network or release credentials."""
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tempfile
import textwrap
import unittest


ACTIONS = Path(__file__).resolve().parents[1]


def find_bash():
    if os.name == "nt":
        for candidate in (
            os.environ.get("ABR_TEST_BASH"),
            r"C:\Program Files\Git\usr\bin\bash.exe",
            r"C:\Program Files\Git\bin\bash.exe",
        ):
            if candidate and Path(candidate).is_file():
                return candidate
    return "bash"


BASH = find_bash()


def run_blocks(action):
    return [textwrap.dedent(block) for block in re.findall(
        r"^      run: \|\n((?:        [^\n]*\n|\n)+)",
        (ACTIONS / action / "action.yml").read_text(encoding="utf-8"), re.MULTILINE)]


class BinaryResolutionTest(unittest.TestCase):
    def test_release_assets_and_checksums(self):
        for action in ("publish-checkpoint", "restore-checkpoint"):
            for runner_os, runner_arch, asset_os, asset_arch in (
                ("Windows", "X64", "windows", "amd64"),
                ("Windows", "ARM64", "windows", "arm64"),
                ("Linux", "X64", "linux", "amd64"),
                ("macOS", "ARM64", "darwin", "arm64"),
            ):
                for corrupt in (False, True):
                    with self.subTest(action=action, os=runner_os, arch=runner_arch, corrupt=corrupt):
                        self.resolve(action, runner_os, runner_arch, asset_os, asset_arch, corrupt)

    def test_windows_source_and_prebuilt_resolution(self):
        for action in ("publish-checkpoint", "restore-checkpoint"):
            for mode in ("source", "prebuilt"):
                with self.subTest(action=action, mode=mode):
                    self.resolve(action, "Windows", "X64", "windows", "amd64", False, mode)

    def resolve(self, action, runner_os, runner_arch, asset_os, asset_arch, corrupt, mode="release"):
        with tempfile.TemporaryDirectory(prefix="action test ") as tmp:
            root = Path(tmp)
            shell_root = str(root)
            if os.name == "nt":
                shell_root = subprocess.check_output(
                    [BASH, "-c", 'cygpath -u "$1"', "--", str(root)], text=True).strip()
            mocks = root / "mocks"
            mocks.mkdir()
            suffix = ".exe" if runner_os == "Windows" else ""
            asset = f"agent-build-reuse-{asset_os}-{asset_arch}{suffix}"
            payload = b"test binary\n"
            (root / asset).write_bytes(payload)
            digest = hashlib.sha256(b"corrupt" if corrupt else payload).hexdigest()
            (root / "SHA256SUMS.txt").write_bytes(f"{digest}  {asset}\n".encode())
            scripts = {
                "uname": 'if [[ "$1" == "-s" ]]; then echo "$TEST_UNAME"; else echo x86_64; fi',
                "cygpath": 'printf "%s\\n" "$2"',
                "curl": 'cp "$TEST_FIXTURES/${2##*/}" "$4"',
                "go": '[[ "$1" == "build" && "$2" == "-o" ]]; cp "$TEST_FIXTURES/$TEST_ASSET" "$3"; chmod +x "$3"',
            }
            for name, script in scripts.items():
                target = mocks / name
                target.write_bytes(("#!/usr/bin/env bash\nset -euo pipefail\n" + script + "\n").encode())
                target.chmod(0o755)
            output = root / "output"
            path_parts = [str(mocks)]
            if os.name == "nt" and Path(BASH).is_file():
                path_parts.append(str(Path(BASH).parent))
            path_parts.append(os.environ["PATH"])
            env = dict(os.environ, PATH=os.pathsep.join(path_parts),
                       RUNNER_OS=runner_os, RUNNER_ARCH=runner_arch, RUNNER_TEMP=shell_root,
                       GITHUB_OUTPUT=shell_root + "/output", TEST_FIXTURES=shell_root,
                       TEST_UNAME={"Windows": "MINGW64_NT-10.0", "Linux": "Linux", "macOS": "Darwin"}[runner_os],
                       INPUT_CLI_BINARY="", INPUT_CLI_VERSION="v0.6.0", INPUT_RELEASE_REPO="example/test",
                       INPUT_CLI_SOURCE_DIR=shell_root, TEST_ASSET=asset)
            expected_binary = shell_root + "/agent-build-reuse" + suffix
            if mode == "source":
                env["INPUT_CLI_VERSION"] = ""
            elif mode == "prebuilt":
                prebuilt = root / "prebuilt.exe"
                prebuilt.write_bytes(payload)
                prebuilt.chmod(0o755)
                env["INPUT_CLI_BINARY"] = shell_root + "/prebuilt.exe"
                expected_binary = env["INPUT_CLI_BINARY"]
            result = subprocess.run([BASH, "-c", run_blocks(action)[0]], env=env,
                                    capture_output=True, text=True)
            binary = root / ("prebuilt.exe" if mode == "prebuilt" else "agent-build-reuse" + suffix)
            if corrupt:
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(binary.exists())
            else:
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(binary.read_bytes(), payload)
                self.assertEqual(output.read_text().strip(), f"bin={expected_binary}")

    def test_all_shell_blocks_parse(self):
        for action in ("publish-checkpoint", "restore-checkpoint"):
            blocks = run_blocks(action)
            self.assertEqual(len(blocks), 2)
            for block in blocks:
                subprocess.run([BASH, "-n"], input=block, text=True, encoding="utf-8", check=True)


if __name__ == "__main__":
    unittest.main()
