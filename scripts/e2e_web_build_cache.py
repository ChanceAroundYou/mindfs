"""Safe per-worktree reuse of an unchanged E2E web build."""
from __future__ import annotations

import hashlib
from contextlib import contextmanager
import fcntl
import json
import os
from pathlib import Path
import platform
import subprocess


MARKER = ".mindfs-e2e-build.json"


@contextmanager
def build_lock(web: Path):
    lock_dir = web / ".vite"
    lock_dir.mkdir(parents=True, exist_ok=True)
    with (lock_dir / "e2e-build.lock").open("a+") as lock:
        fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
        try:
            yield
        finally:
            fcntl.flock(lock.fileno(), fcntl.LOCK_UN)


def git_output(root: Path, *args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=root, text=True).strip()


def build_fingerprint(root: Path, env: dict[str, str], deploy_prefix: str) -> str | None:
    web = root / "web"
    try:
        dirty = git_output(root, "status", "--porcelain", "--untracked-files=all", "--", "web")
        if dirty:
            return None
        tracked_env = set(git_output(root, "ls-files", "--", "web/.env*").splitlines())
        if any(path.relative_to(root).as_posix() not in tracked_env for path in web.glob(".env*")):
            return None
        if any(name.startswith("VITE_") and name != "VITE_MIND_FS_BASE" for name in env):
            return None
        web_tree = git_output(root, "rev-parse", "HEAD:web")
        node = subprocess.check_output(["node", "--version"], text=True).strip()
    except (OSError, subprocess.CalledProcessError):
        return None

    material = json.dumps(
        {
            "web_tree": web_tree,
            "deploy_prefix": deploy_prefix,
            "build_stamp": env.get("MFS_BUILD_STAMP", ""),
            "node": node,
            "platform": platform.system(),
            "architecture": platform.machine(),
        },
        sort_keys=True,
        separators=(",", ":"),
    ).encode()
    return hashlib.sha256(material).hexdigest()


def cache_matches(dist: Path, fingerprint: str | None) -> bool:
    if not fingerprint or not (dist / "index.html").is_file():
        return False
    try:
        marker = json.loads((dist / MARKER).read_text(encoding="utf-8"))
    except (OSError, UnicodeError, json.JSONDecodeError):
        return False
    return marker == {"fingerprint": fingerprint}


def write_cache_marker(dist: Path, fingerprint: str) -> None:
    marker = dist / MARKER
    temporary = marker.with_name(marker.name + ".tmp")
    temporary.write_text(json.dumps({"fingerprint": fingerprint}) + "\n", encoding="utf-8")
    os.replace(temporary, marker)
