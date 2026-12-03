#!/usr/bin/env python3
"""Check that the release packages in a goreleaser dist directory hold what the manifests in
required/ list: the files, an executable binary and, for Linux packages, the four maintainer
scripts. Reads deb, rpm, apk, tar.gz and zip files with the standard library only.

usage: check_package_contents.py DIST_DIR --goos linux|darwin|windows
"""

import argparse
import io
import struct
import sys
import tarfile
import zipfile
from dataclasses import dataclass, field
from pathlib import Path

REQUIRED_DIR = Path(__file__).resolve().parent / "required"

# The package formats a build for each OS must produce.
EXPECTED_FORMATS = {
    "linux": {"deb", "rpm", "apk", "tar.gz"},
    "darwin": {"zip"},
    "windows": {"zip"},
}

SCRIPTS = {"pre-install", "post-install", "pre-remove", "post-remove"}
BINARIES = {"observe-agent", "observe-agent.exe"}


@dataclass
class Package:
    files: dict = field(default_factory=dict)  # path -> mode
    scripts: set = field(default_factory=set)  # names from SCRIPTS that are not empty


def normalize(path: str, absolute: bool) -> str:
    path = path.removeprefix("./").lstrip("/")
    return "/" + path if absolute else path


def read_tar(fileobj, absolute: bool, script_names: dict) -> Package:
    package = Package()
    with tarfile.open(fileobj=fileobj, mode="r:*") as tar:
        for member in tar:
            path = normalize(member.name, absolute)
            if member.isfile():
                package.files[path] = member.mode
            name = script_names.get(path.lstrip("/"))
            if name and member.isfile() and member.size > 0:
                package.scripts.add(name)
    return package


def read_archive(path: Path) -> Package:
    with path.open("rb") as f:
        return read_tar(f, absolute=False, script_names={})


def read_zip(path: Path) -> Package:
    package = Package()
    with zipfile.ZipFile(path) as z:
        for info in z.infolist():
            if not info.is_dir():
                package.files[info.filename] = info.external_attr >> 16
    return package


APK_SCRIPTS = {
    ".pre-install": "pre-install",
    ".post-install": "post-install",
    ".pre-deinstall": "pre-remove",
    ".post-deinstall": "post-remove",
}


def read_apk(path: Path) -> Package:
    # The signature, control and data parts are gzip streams that a tar reader sees as one.
    with path.open("rb") as f:
        package = read_tar(f, absolute=True, script_names=APK_SCRIPTS)
    return package


DEB_SCRIPTS = {"preinst": "pre-install", "postinst": "post-install", "prerm": "pre-remove", "postrm": "post-remove"}


def read_ar(path: Path) -> dict:
    members = {}
    with path.open("rb") as f:
        if f.read(8) != b"!<arch>\n":
            raise ValueError(f"{path} is not an ar archive")
        while header := f.read(60):
            name = header[:16].decode().strip().rstrip("/")
            size = int(header[48:58])
            if name in ("control.tar.gz", "control.tar.xz", "data.tar.gz", "data.tar.xz"):
                members[name] = f.read(size)
            else:
                f.seek(size, io.SEEK_CUR)
            if size % 2:
                f.seek(1, io.SEEK_CUR)
    return members


def read_deb(path: Path) -> Package:
    members = read_ar(path)
    control = next((v for k, v in members.items() if k.startswith("control.tar")), None)
    data = next((v for k, v in members.items() if k.startswith("data.tar")), None)
    if control is None or data is None:
        raise ValueError(f"{path} lacks its control or data part")
    package = read_tar(io.BytesIO(data), absolute=True, script_names={})
    scripts = read_tar(io.BytesIO(control), absolute=False, script_names=DEB_SCRIPTS)
    package.scripts = scripts.scripts
    return package


RPM_TAGS = {
    1030: "modes",
    1116: "dirindexes",
    1117: "basenames",
    1118: "dirnames",
    1023: "pre-install",
    1024: "post-install",
    1025: "pre-remove",
    1026: "post-remove",
}


def read_rpm_header(f, pad: bool) -> dict:
    magic, _, nindex, hsize = struct.unpack(">4sIII", f.read(16))
    if magic != b"\x8e\xad\xe8\x01":
        raise ValueError("bad rpm header magic")
    entries = [struct.unpack(">IIII", f.read(16)) for _ in range(nindex)]
    store = f.read(hsize)
    if pad:
        f.seek((8 - (16 + 16 * nindex + hsize) % 8) % 8, io.SEEK_CUR)
    tags = {}
    for tag, kind, offset, count in entries:
        name = RPM_TAGS.get(tag)
        if name is None:
            continue
        if kind == 3:
            tags[name] = list(struct.unpack_from(f">{count}H", store, offset))
        elif kind == 4:
            tags[name] = list(struct.unpack_from(f">{count}I", store, offset))
        elif kind in (6, 9):
            tags[name] = store[offset : store.index(b"\0", offset)].decode()
        elif kind == 8:
            values = []
            for _ in range(count):
                end = store.index(b"\0", offset)
                values.append(store[offset:end].decode())
                offset = end + 1
            tags[name] = values
    return tags


def read_rpm(path: Path) -> Package:
    with path.open("rb") as f:
        if f.read(4) != b"\xed\xab\xee\xdb":
            raise ValueError(f"{path} is not an rpm")
        f.seek(96)
        read_rpm_header(f, pad=True)  # the signature
        header = read_rpm_header(f, pad=False)
    package = Package()
    for base, index, mode in zip(header["basenames"], header["dirindexes"], header["modes"]):
        package.files[header["dirnames"][index] + base] = mode
    package.scripts = {name for name in SCRIPTS if header.get(name, "").strip()}
    return package


def find_packages(dist: Path):
    """Yield (format, manifest, path) for each package under dist."""
    for path in sorted(dist.rglob("*")):
        name = path.name
        if not path.is_file() or "termux" in name:
            continue
        if name.endswith(".deb"):
            yield "deb", "linux-package", path
        elif name.endswith(".rpm"):
            yield "rpm", "linux-package", path
        elif name.endswith(".apk"):
            yield "apk", "linux-package", path
        elif name.endswith(".tar.gz") and "_Linux_" in name:
            yield "tar.gz", "linux-archive", path
        elif name.endswith(".zip") and "_Windows_" in name:
            yield "zip", "windows-archive", path
        elif name.endswith(".zip") and "_Darwin_" in name:
            yield "zip", "macos-archive", path


READERS = {"deb": read_deb, "rpm": read_rpm, "apk": read_apk, "tar.gz": read_archive, "zip": read_zip}


def required_paths(manifest: str) -> list:
    lines = (REQUIRED_DIR / f"{manifest}.txt").read_text().splitlines()
    return [line.strip() for line in lines if line.strip() and not line.startswith("#")]


def check_package(fmt: str, manifest: str, package: Package) -> list:
    """Return the problems with one package."""
    problems = [f"missing {path}" for path in required_paths(manifest) if path not in package.files]
    for path, mode in package.files.items():
        if path.rsplit("/", 1)[-1] in BINARIES and not mode & 0o111:
            problems.append(f"{path} is not executable (mode {mode:o})")
    if manifest == "linux-package":
        problems += [f"missing the {name} script" for name in sorted(SCRIPTS - package.scripts)]
    return problems


def check_dist(dist: Path, goos: str) -> list:
    """Return the problems with the packages in dist for a build of goos."""
    problems = []
    seen = set()
    for fmt, manifest, path in find_packages(dist):
        seen.add(fmt)
        try:
            found = check_package(fmt, manifest, READERS[fmt](path))
        except (OSError, ValueError, KeyError, struct.error, tarfile.TarError, zipfile.BadZipFile) as e:
            found = [f"cannot read it: {e!r}"]
        problems += [f"{path.name}: {p}" for p in found]
    problems += [f"no {fmt} package under {dist}" for fmt in sorted(EXPECTED_FORMATS[goos] - seen)]
    return problems


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("dist", type=Path)
    parser.add_argument("--goos", required=True, choices=sorted(EXPECTED_FORMATS))
    args = parser.parse_args()
    problems = check_dist(args.dist, args.goos)
    for problem in problems:
        print(f"::error::{problem}")
    if not problems:
        print(f"every {args.goos} package under {args.dist} holds the required files")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
