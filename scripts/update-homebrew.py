#!/usr/bin/env python3
"""Render the binary formula from a release's SHA256SUMS.txt (no network access)."""
import argparse
from pathlib import Path
import re

def render(tag, checksums):
    if not re.fullmatch(r'v\d+\.\d+\.\d+', tag):
        raise ValueError('expected a stable release tag, e.g. v0.4.0')
    sums = {}
    for line in checksums.splitlines():
        match = re.fullmatch(r'([a-fA-F0-9]{64}) [ *](\S+)', line)
        if not match or match[2] in sums:
            raise ValueError('malformed or duplicate checksum entry')
        sums[match[2]] = match[1].lower()
    lines = [
        'class AgentBuildReuse < Formula',
        '  desc "Reuse validated coding-agent build work in CI"',
        '  homepage "https://github.com/cdsap/agent-build-reuse"',
        f'  version "{tag[1:]}"',
        '  license "Apache-2.0"',
    ]
    for os, block in (('darwin', 'macos'), ('linux', 'linux')):
        lines.extend(['', f'  on_{block} do'])
        for arch, condition in (('arm64', 'arm'), ('amd64', 'intel')):
            asset = f'agent-build-reuse-{os}-{arch}'
            if asset not in sums:
                raise ValueError(f'missing checksum: {asset}')
            lines.extend([
                f'    on_{condition} do',
                f'      url "https://github.com/cdsap/agent-build-reuse/releases/download/{tag}/{asset}"',
                f'      sha256 "{sums[asset]}"',
                '    end',
            ])
        lines.append('  end')
    lines.extend([
        '', '  def install',
        '    bin.install "agent-build-reuse-#{OS.kernel_name.downcase}-#{Hardware::CPU.arm? ? "arm64" : "amd64"}" => "agent-build-reuse"',
        '    (bin/"agent-build-reuse").chmod 0755',
        '  end', '', '  test do',
        '    assert_match "agent-build-reuse v#{version}", shell_output("#{bin}/agent-build-reuse version")',
        '  end', 'end', '',
    ])
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('tag')
    parser.add_argument('checksums', type=Path)
    parser.add_argument('output', type=Path, nargs='?', default=Path('Formula/agent-build-reuse.rb'))
    args = parser.parse_args()
    try:
        formula = render(args.tag, args.checksums.read_text())
    except ValueError as error:
        parser.error(str(error))
    args.output.write_text(formula)


if __name__ == '__main__':
    main()
