#!/usr/bin/env python3
"""Link a matching main-worktree web install instead of reinstalling 500+ MB."""
from __future__ import annotations

import json
import os
from pathlib import Path
import platform
import subprocess
import sys


def worktrees(root: Path) -> list[tuple[Path, str]]:
    output = subprocess.check_output(
        ["git", "worktree", "list", "--porcelain"], cwd=root, text=True
    )
    result: list[tuple[Path, str]] = []
    current: Path | None = None
    branch = ""
    for line in [*output.splitlines(), ""]:
        if line.startswith("worktree "):
            current = Path(line.removeprefix("worktree "))
            branch = ""
        elif line.startswith("branch "):
            branch = line.removeprefix("branch refs/heads/")
        elif not line and current is not None:
            result.append((current, branch))
            current = None
    return result


def normalized_arch() -> str:
    value = platform.machine().lower()
    return {"amd64": "x64", "x86_64": "x64", "aarch64": "arm64", "i386": "ia32"}.get(value, value)


def platform_mismatch(package: dict) -> bool:
    systems = package.get("os")
    cpus = package.get("cpu")
    system = {"windows": "win32", "darwin": "darwin", "linux": "linux"}.get(
        platform.system().lower(), platform.system().lower()
    )
    arch = normalized_arch()
    def excluded(values: list[str] | None, current: str) -> bool:
        if not values:
            return False
        denied = f"!{current}" in values
        allowed = [value for value in values if not value.startswith("!")]
        return denied or bool(allowed) and current not in allowed

    return excluded(systems, system) or excluded(cpus, arch)


def installed_tree_matches(web: Path) -> bool:
    lock = web / "package-lock.json"
    installed = web / "node_modules" / ".package-lock.json"
    try:
        expected_lock_bytes = lock.read_bytes()
        expected_lock = json.loads(expected_lock_bytes)
        actual_lock = json.loads(installed.read_text(encoding="utf-8"))
    except (OSError, UnicodeError, json.JSONDecodeError):
        return False
    if expected_lock.get("name") != actual_lock.get("name"):
        return False
    if expected_lock.get("lockfileVersion") != actual_lock.get("lockfileVersion"):
        return False
    expected = expected_lock.get("packages")
    actual = actual_lock.get("packages")
    if not isinstance(expected, dict) or not isinstance(actual, dict):
        return False
    if not actual:
        return False
    for name, installed_package in actual.items():
        if name == "":
            continue
        locked_package = expected.get(name)
        if not isinstance(locked_package, dict) or not isinstance(installed_package, dict):
            return False
        package_dir = web / "node_modules" / name.removeprefix("node_modules/")
        if not package_dir.is_dir():
            return False
        for field in ("version", "resolved", "integrity"):
            locked_value = locked_package.get(field)
            if locked_value is not None and installed_package.get(field) != locked_value:
                return False
    for name, locked_package in expected.items():
        if name == "" or name in actual or not isinstance(locked_package, dict):
            continue
        if locked_package.get("optional") or platform_mismatch(locked_package):
            continue
        return False
    return True


def verified_link(web: Path) -> bool:
    destination = web / "node_modules"
    return destination.is_symlink() and destination.is_dir() and installed_tree_matches(web)


def destination_status(web: Path, is_primary: bool) -> str:
    destination = web / "node_modules"
    if destination.is_symlink():
        return "linked" if verified_link(web) else "invalid-link"
    if destination.exists():
        return "primary" if is_primary and installed_tree_matches(web) else "private"
    return "missing"


def main() -> int:
    root = Path(__file__).resolve().parent.parent
    web = root / "web"
    destination = web / "node_modules"
    check_only = "--check" in sys.argv[1:]
    rows = worktrees(root)
    is_primary = any(candidate.resolve() == root and branch == "main" for candidate, branch in rows)
    status = destination_status(web, is_primary)
    if not check_only:
        if status == "linked":
            print(f"[web-deps] using linked install: {destination.resolve()}")
            return 0
        if status == "primary":
            print(f"[web-deps] using verified primary install: {destination}")
            return 0
        if status == "private":
            print(
                f"[web-deps] refusing a private node_modules copy in this worktree: {destination}",
                file=sys.stderr,
            )
            return 1
        if status == "invalid-link":
            print(f"[web-deps] broken or mismatched node_modules link: {destination}", file=sys.stderr)
            return 1

    candidates = []
    for candidate, branch in rows:
        if candidate.resolve() == root:
            continue
        candidate_web = candidate / "web"
        if (candidate_web / "package.json").is_file() and (
            candidate_web / "package-lock.json"
        ).is_file():
            if (
                (candidate_web / "package.json").read_bytes() == (web / "package.json").read_bytes()
                and (candidate_web / "package-lock.json").read_bytes()
                == (web / "package-lock.json").read_bytes()
                and installed_tree_matches(candidate_web)
            ):
                candidates.append((candidate_web / "node_modules", branch))
    if not candidates:
        print(
            "[web-deps] no worktree has a matching verified install; run `cd web && npm ci`",
            file=sys.stderr,
        )
        return 1
    source, _ = sorted(candidates, key=lambda item: (item[1] != "main", str(item[0])))[0]
    if check_only:
        print(f"[web-deps] verified shared install available: {source.resolve()}")
        return 0
    try:
        os.symlink(source.resolve(), destination, target_is_directory=True)
    except FileExistsError:
        if verified_link(web):
            print(f"[web-deps] another setup linked {destination.resolve()}")
            return 0
        print(f"[web-deps] concurrent setup left an invalid destination: {destination}", file=sys.stderr)
        return 1
    print(f"[web-deps] linked matching install: {destination} -> {source.resolve()}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
