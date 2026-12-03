#!/usr/bin/env python3
"""Fail when a release package under a goreleaser dist directory is larger than its limit in
size_limits.json, in bytes. The limits sit about 10% above the largest package of the latest
release, so an upgrade that bloats the binary fails until a person raises the limit.

usage: check_package_size.py DIST_DIR
"""

import argparse
import json
import os
import sys
from pathlib import Path

from check_package_contents import find_packages

LIMITS = Path(__file__).resolve().parent / "size_limits.json"


def limit_key(fmt: str, manifest: str) -> str:
    return fmt if manifest == "linux-package" else manifest


def check_sizes(dist: Path, limits: dict) -> tuple:
    """Return report lines for every package under dist and the problems among them."""
    lines, problems = [], []
    for fmt, manifest, path in find_packages(dist):
        key = limit_key(fmt, manifest)
        size, limit = path.stat().st_size, limits.get(key)
        if limit is None:
            problems.append(f"{path.name}: no limit for {key} in {LIMITS.name}")
            continue
        lines.append(f"{path.name}: {size / 1e6:.1f} MB of {limit / 1e6:.0f} MB")
        if size > limit:
            problems.append(f"{path.name} is {size} bytes, over the {limit} byte limit for {key}")
    if not lines and not problems:
        problems.append(f"no package under {dist}")
    return lines, problems


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("dist", type=Path)
    args = parser.parse_args()
    lines, problems = check_sizes(args.dist, json.loads(LIMITS.read_text()))
    print("\n".join(lines))
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(summary, "a") as f:
            f.write("\n".join(f"- {line}" for line in lines) + "\n")
    for problem in problems:
        print(f"::error::{problem}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
