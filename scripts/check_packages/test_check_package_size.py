import json
import tempfile
import unittest
from pathlib import Path

import check_package_size as s


class CheckPackageSize(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())

    def sparse(self, name: str, size: int):
        with (self.dir / name).open("wb") as f:
            f.truncate(size)

    def test_a_package_within_its_limit_passes(self):
        self.sparse("observe-agent_1_amd64.deb", 70_000_000)
        lines, problems = s.check_sizes(self.dir, {"deb": 74_000_000})
        self.assertEqual(["observe-agent_1_amd64.deb: 70.0 MB of 74 MB"], lines)
        self.assertEqual([], problems)

    def test_a_package_over_its_limit_fails(self):
        self.sparse("observe-agent_Windows_x86_64.zip", 80_000_000)
        _, problems = s.check_sizes(self.dir, {"windows-archive": 76_000_000})
        self.assertEqual(["observe-agent_Windows_x86_64.zip is 80000000 bytes, over the 76000000 byte limit for windows-archive"], problems)

    def test_a_package_without_a_limit_fails(self):
        self.sparse("observe-agent_1_x86_64.apk", 1)
        _, problems = s.check_sizes(self.dir, {})
        self.assertEqual(["observe-agent_1_x86_64.apk: no limit for apk in size_limits.json"], problems)

    def test_an_empty_dist_fails(self):
        _, problems = s.check_sizes(self.dir, {"deb": 1})
        self.assertEqual([f"no package under {self.dir}"], problems)

    def test_the_limits_cover_every_package_kind(self):
        self.assertEqual(
            {"deb", "rpm", "apk", "linux-archive", "windows-archive", "macos-archive"},
            set(json.loads(s.LIMITS.read_text())),
        )


if __name__ == "__main__":
    unittest.main()
