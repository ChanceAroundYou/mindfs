#!/usr/bin/env python3
"""Choose a safe Vitest scope for the current web changes."""
from __future__ import annotations

import argparse
from pathlib import Path
import subprocess
import sys


CROSS_REPO_MARKERS = (
    "server/",
    "cli/",
    "scripts/",
    "docs/",
    "Makefile",
    "AGENTS.md",
    ".gitignore",
    "agents.json",
    ".claude/",
    ".github/",
    "internal/",
    "e2e/",
    "README.md",
    "README.zh.md",
)


def choose_scope(files: list[str], untracked: bool = False) -> str:
    web_files = [path.replace("\\", "/") for path in files if path.replace("\\", "/").startswith("web/")]
    if untracked and web_files:
        return "full"
    if web_files and not all(
        path.startswith("web/tests/")
        and path.count("/") == 2
        and path.endswith((".test.ts", ".test.mjs"))
        for path in web_files
    ):
        return "full"
    if any(is_cross_repo_path(path) for path in files):
        return "cross"
    return "changed" if web_files else "skip"


def is_cross_repo_path(path: str) -> bool:
    path = path.replace("\\", "/")
    return (
        path.startswith(("server/", "cli/", "scripts/", "docs/", ".claude/", ".github/", "internal/", "e2e/"))
        or path in {"Makefile", "AGENTS.md", ".gitignore", "agents.json", "release-notes.md", "README.md", "README.zh.md"}
    )


def cross_contract_tests(root: Path) -> list[str]:
    test_dir = root / "web" / "tests"
    matches = []
    for path in sorted((*test_dir.glob("*.test.ts"), *test_dir.glob("*.test.mjs"))):
        try:
            source = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError):
            continue
        if any(marker in source for marker in CROSS_REPO_MARKERS):
            matches.append(path.relative_to(root / "web").as_posix())
    return matches


def resolve_base(requested: str, origin_main_available: bool) -> str:
    return requested or ("origin/main" if origin_main_available else "HEAD")


def git_names(*args: str) -> list[str]:
    output = subprocess.check_output(["git", *args], text=True)
    return [line for line in output.splitlines() if line]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", nargs="?", default="")
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--npm", default="npm")
    args = parser.parse_args()
    origin_main_available = subprocess.run(
        ["git", "rev-parse", "--verify", "-q", "origin/main"],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        check=False,
    ).returncode == 0
    base = resolve_base(args.base, origin_main_available)
    tracked = git_names("diff", "--no-renames", "--name-only", base, "--")
    untracked = git_names("ls-files", "--others", "--exclude-standard")
    files = tracked + untracked
    scope = choose_scope(
        files,
        any(path.replace("\\", "/").startswith("web/") for path in untracked),
    )
    if not args.run:
        print(scope)
        return 0
    web = Path("web")
    if scope == "skip":
        print("[web-test] no web or cross-repository contract changes: skipped")
        return 0
    if scope == "full":
        print("[web-test] web source/config/dependency changes: full typecheck + Vitest")
        subprocess.run([args.npm, "run", "typecheck"], cwd=web, check=True)
        subprocess.run([args.npm, "test"], cwd=web, check=True)
        return 0
    if scope == "changed":
        print("[web-test] test-only changes: Vitest changed selection")
        subprocess.run([args.npm, "test", "--", "--changed", base], cwd=web, check=True)
        return 0

    selected = set(cross_contract_tests(Path.cwd()))
    selected.update(
        path.removeprefix("web/")
        for path in files
        if path.startswith("web/tests/") and path.endswith((".test.ts", ".test.mjs"))
    )
    if not selected:
        print("[web-test] cross-repository dependency map is empty: falling back to full Vitest")
        subprocess.run([args.npm, "test"], cwd=web, check=True)
        return 0
    print(f"[web-test] cross-repository contract tier: {len(selected)} test files")
    subprocess.run([args.npm, "test", "--", *sorted(selected)], cwd=web, check=True)
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except subprocess.CalledProcessError as error:
        print("web test scope: command failed", file=sys.stderr)
        raise SystemExit(error.returncode)
