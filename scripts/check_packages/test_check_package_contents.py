import io
import struct
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

import check_package_contents as c


def tar_bytes(files: dict) -> bytes:
    """A gzip tar of {name: (mode, content)}."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tar:
        for name, (mode, content) in files.items():
            info = tarfile.TarInfo(name)
            info.size, info.mode = len(content), mode
            tar.addfile(info, io.BytesIO(content))
    return buf.getvalue()


def ar_bytes(members: dict) -> bytes:
    out = b"!<arch>\n"
    for name, data in members.items():
        out += f"{name + '/':<16}{0:<12}{0:<6}{0:<6}{100644:<8}{len(data):<10}`\n".encode() + data
        out += b"\n" if len(data) % 2 else b""
    return out


def rpm_header(tags: dict) -> bytes:
    """An rpm header holding string, string array and int tags."""
    entries, store = b"", b""
    for tag, value in tags.items():
        offset = len(store)
        if isinstance(value, str):
            kind, count, data = 6, 1, value.encode() + b"\0"
        elif isinstance(value[0], str):
            kind, count, data = 8, len(value), b"".join(v.encode() + b"\0" for v in value)
        elif tag == 1030:
            kind, count, data = 3, len(value), struct.pack(f">{len(value)}H", *value)
        else:
            kind, count, data = 4, len(value), struct.pack(f">{len(value)}I", *value)
        entries += struct.pack(">IIII", tag, kind, offset, count)
        store += data
    return b"\x8e\xad\xe8\x01" + bytes(4) + struct.pack(">II", len(tags), len(store)) + entries + store


def rpm_bytes(files: dict, scripts: dict) -> bytes:
    dirs = sorted({path.rsplit("/", 1)[0] + "/" for path in files})
    tags = {
        1117: [path.rsplit("/", 1)[1] for path in files],
        1118: dirs,
        1116: [dirs.index(path.rsplit("/", 1)[0] + "/") for path in files],
        1030: list(files.values()),
        **scripts,
    }
    signature = rpm_header({})
    return b"\xed\xab\xee\xdb" + bytes(92) + signature + rpm_header(tags)


GOOD_DEB = {
    "control.tar.gz": tar_bytes({f"./{n}": (0o755, b"#!/bin/sh\n") for n in c.DEB_SCRIPTS}),
    "data.tar.gz": tar_bytes(
        {
            "./usr/bin/observe-agent": (0o755, b"bin"),
            "./etc/observe-agent/observe-agent.yaml": (0o644, b"x"),
            "./lib/systemd/system/observe-agent.service": (0o644, b"x"),
        }
    ),
}


class CheckPackageContents(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())

    def write(self, name: str, data: bytes) -> Path:
        path = self.dir / name
        path.write_bytes(data)
        return path

    def test_deb_with_everything_passes(self):
        path = self.write("observe-agent_1_amd64.deb", ar_bytes(GOOD_DEB))
        package = c.read_deb(path)
        self.assertEqual([], c.check_package("deb", "linux-package", package))

    def test_deb_reports_a_missing_file_and_script(self):
        members = dict(GOOD_DEB)
        members["control.tar.gz"] = tar_bytes({"./preinst": (0o755, b"x"), "./postrm": (0o755, b"")})
        members["data.tar.gz"] = tar_bytes({"./usr/bin/observe-agent": (0o644, b"bin")})
        package = c.read_deb(self.write("a.deb", ar_bytes(members)))
        problems = c.check_package("deb", "linux-package", package)
        self.assertIn("missing /etc/observe-agent/observe-agent.yaml", problems)
        self.assertIn("/usr/bin/observe-agent is not executable (mode 644)", problems)
        self.assertEqual(
            ["missing the post-install script", "missing the post-remove script", "missing the pre-remove script"],
            [p for p in problems if "script" in p],
        )

    def test_rpm(self):
        files = {
            "/usr/bin/observe-agent": 0o100755,
            "/etc/observe-agent/observe-agent.yaml": 0o100644,
            "/lib/systemd/system/observe-agent.service": 0o100644,
        }
        scripts = {1023: "a", 1024: "b", 1025: "c", 1026: "d"}
        package = c.read_rpm(self.write("a.rpm", rpm_bytes(files, scripts)))
        self.assertEqual(files, package.files)
        self.assertEqual([], c.check_package("rpm", "linux-package", package))

        del scripts[1025]
        package = c.read_rpm(self.write("b.rpm", rpm_bytes(files, scripts)))
        self.assertEqual(["missing the pre-remove script"], c.check_package("rpm", "linux-package", package))

    def test_apk_reads_its_scripts(self):
        data = {n: (0o755, b"#!/bin/sh\n") for n in c.APK_SCRIPTS}
        data["usr/bin/observe-agent"] = (0o755, b"bin")
        package = c.read_apk(self.write("a.apk", tar_bytes(data)))
        self.assertEqual(c.SCRIPTS, package.scripts)
        self.assertIn("/usr/bin/observe-agent", package.files)

    def test_zip_archive(self):
        path = self.dir / "observe-agent_Windows_x86_64.zip"
        with zipfile.ZipFile(path, "w") as z:
            z.writestr(zipfile.ZipInfo("observe-agent.yaml"), "x")
        package = c.read_zip(path)
        self.assertEqual(["missing observe-agent.exe"], c.check_package("zip", "windows-archive", package))

    def test_dist_needs_every_expected_format(self):
        self.write("observe-agent_Linux_x86_64.tar.gz", tar_bytes({n: (0o755, b"x") for n in ("observe-agent", "observe-agent.yaml", "observe-agent.service")}))
        self.write("observe-agent_1_amd64.deb", ar_bytes(GOOD_DEB))
        problems = c.check_dist(self.dir, "linux")
        self.assertEqual(["no apk package under " + str(self.dir), "no rpm package under " + str(self.dir)], problems)

    def test_dist_reports_an_unreadable_package(self):
        self.write("observe-agent_Windows_x86_64.zip", b"not a zip")
        problems = c.check_dist(self.dir, "windows")
        self.assertEqual(1, len(problems))
        self.assertIn("observe-agent_Windows_x86_64.zip: cannot read it", problems[0])

    def test_termux_packages_are_skipped(self):
        self.write("observe-agent_1_aarch64.termux.deb", b"x")
        self.assertEqual([], list(c.find_packages(self.dir)))


if __name__ == "__main__":
    unittest.main()
