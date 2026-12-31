#!/usr/bin/env python3
"""Choose a safe Vitest scope for the current web changes."""
from __future__ import annotations

import subprocess
import sys


def choose_scope(files: list[str], untracked: bool = False) -> str:
    web_files = [path.replace("\\", "/") for path in files if path.replace("\\", "/").startswith("web/")]
    if not web_files:
        return "skip"
    if untracked:
        return "full"
    if all(
        path.startswith("web/tests/")
        and path.count("/") == 2
        and path.endswith((".test.ts", ".test.mjs"))
        for path in web_files
    ):
        return "changed"
    return "full"


def resolve_base(requested: str, origin_main_available: bool) -> str:
    return requested or ("origin/main" if origin_main_available else "HEAD")


def git_names(*args: str) -> list[str]:
    output = subprocess.check_output(["git", *args], text=True)
    return [line for line in output.splitlines() if line]


def main() -> int:
    requested = sys.argv[1] if len(sys.argv) > 1 else ""
    origin_main_available = subprocess.run(
        ["git", "rev-parse", "--verify", "-q", "origin/main"],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        check=False,
    ).returncode == 0
    base = resolve_base(requested, origin_main_available)
    tracked = git_names("diff", "--no-renames", "--name-only", base, "--")
    untracked = git_names("ls-files", "--others", "--exclude-standard")
    print(choose_scope(tracked + untracked, any(path.replace("\\", "/").startswith("web/") for path in untracked)))
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except subprocess.CalledProcessError as error:
        print(f"web test scope: cannot inspect changes against {sys.argv[1:]}", file=sys.stderr)
        raise SystemExit(error.returncode)
