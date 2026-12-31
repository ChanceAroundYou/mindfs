import json
from pathlib import Path
import subprocess
import tempfile
import unittest

from e2e_web_build_cache import build_fingerprint, build_lock, cache_matches, write_cache_marker


class E2EWebBuildCacheTest(unittest.TestCase):
    def make_repo(self, root: Path) -> None:
        subprocess.run(["git", "init", "-q"], cwd=root, check=True)
        subprocess.run(["git", "config", "user.name", "Test"], cwd=root, check=True)
        subprocess.run(["git", "config", "user.email", "test@example.invalid"], cwd=root, check=True)
        web = root / "web"
        (web / "src").mkdir(parents=True)
        (web / "src" / "App.tsx").write_text("export {}\n", encoding="utf-8")
        (web / ".env").write_text("VITE_MIND_FS_BASE=/mindfs\n", encoding="utf-8")
        subprocess.run(["git", "add", "web"], cwd=root, check=True)
        subprocess.run(["git", "commit", "-qm", "fixture"], cwd=root, check=True)

    def test_clean_committed_web_tree_has_reusable_fingerprint(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_repo(root)
            self.assertIsNotNone(
                build_fingerprint(root, {"VITE_MIND_FS_BASE": "/mindfs"}, "/mindfs")
            )

    def test_dirty_or_untracked_web_inputs_disable_reuse(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_repo(root)
            env = {"VITE_MIND_FS_BASE": "/mindfs"}
            (root / "web" / "src" / "App.tsx").write_text("export const changed = true\n", encoding="utf-8")
            self.assertIsNone(build_fingerprint(root, env, "/mindfs"))

    def test_extra_vite_or_local_env_inputs_disable_reuse(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_repo(root)
            self.assertIsNone(
                build_fingerprint(
                    root,
                    {"VITE_MIND_FS_BASE": "/mindfs", "VITE_PRIVATE_FLAG": "x"},
                    "/mindfs",
                )
            )
            (root / "web" / ".env.local").write_text("VITE_EXTRA=1\n", encoding="utf-8")
            self.assertIsNone(
                build_fingerprint(root, {"VITE_MIND_FS_BASE": "/mindfs"}, "/mindfs")
            )

    def test_build_stamp_changes_fingerprint(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_repo(root)
            base = {"VITE_MIND_FS_BASE": "/mindfs"}
            first = build_fingerprint(root, base, "/mindfs")
            second = build_fingerprint(
                root, {**base, "MFS_BUILD_STAMP": "forced-stamp"}, "/mindfs"
            )
            self.assertNotEqual(first, second)

    def test_cached_dist_requires_matching_marker_and_index(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            dist = Path(temp) / "dist"
            dist.mkdir()
            (dist / "index.html").write_text("<!doctype html>", encoding="utf-8")
            self.assertFalse(cache_matches(dist, "abc"))
            write_cache_marker(dist, "abc")
            self.assertTrue(cache_matches(dist, "abc"))
            self.assertFalse(cache_matches(dist, "def"))
            (dist / "index.html").unlink()
            self.assertFalse(cache_matches(dist, "abc"))

    def test_build_lock_is_worktree_local_and_created_on_demand(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            web = Path(temp) / "web"
            web.mkdir()
            with build_lock(web):
                self.assertTrue((web / ".vite" / "e2e-build.lock").is_file())


if __name__ == "__main__":
    unittest.main()
