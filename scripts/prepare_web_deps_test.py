import json
from pathlib import Path
import tempfile
import unittest

from prepare_web_deps import destination_status, installed_tree_matches, platform_mismatch, verified_link


class PrepareWebDepsTest(unittest.TestCase):
    def make_install(self, root: Path, installed: dict) -> None:
        web = root / "web"
        modules = web / "node_modules"
        modules.mkdir(parents=True)
        expected = {
            "name": "mindfs-web",
            "lockfileVersion": 3,
            "packages": {
                "": {"name": "mindfs-web", "version": "1.0.0"},
                "node_modules/vite": {
                    "version": "5.4.0",
                    "resolved": "https://registry.invalid/vite.tgz",
                    "integrity": "sha512-locked",
                },
                "node_modules/native-win": {
                    "version": "1.0.0",
                    "optional": True,
                    "os": ["win32"],
                },
            },
        }
        actual = {
            "name": expected["name"],
            "lockfileVersion": expected["lockfileVersion"],
            "packages": {
                "node_modules/vite": {
                    "version": "5.4.0",
                    "resolved": "https://registry.invalid/vite.tgz",
                    "integrity": "sha512-locked",
                },
                **installed,
            },
        }
        (web / "package-lock.json").write_text(json.dumps(expected), encoding="utf-8")
        (modules / ".package-lock.json").write_text(json.dumps(actual), encoding="utf-8")
        (modules / "vite").mkdir(parents=True)

    def test_matching_install_allows_platform_optional_packages_to_be_absent(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            self.assertTrue(installed_tree_matches(root / "web"))

    def test_mismatched_installed_version_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            hidden_path = root / "web" / "node_modules" / ".package-lock.json"
            hidden = json.loads(hidden_path.read_text(encoding="utf-8"))
            hidden["packages"]["node_modules/vite"]["version"] = "4.0.0"
            hidden_path.write_text(json.dumps(hidden), encoding="utf-8")
            self.assertFalse(installed_tree_matches(root / "web"))

    def test_missing_installed_version_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            hidden_path = root / "web" / "node_modules" / ".package-lock.json"
            hidden = json.loads(hidden_path.read_text(encoding="utf-8"))
            del hidden["packages"]["node_modules/vite"]["version"]
            hidden_path.write_text(json.dumps(hidden), encoding="utf-8")
            self.assertFalse(installed_tree_matches(root / "web"))

    def test_missing_required_package_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            lock_path = root / "web" / "package-lock.json"
            lock = json.loads(lock_path.read_text(encoding="utf-8"))
            lock["packages"]["node_modules/vitest"] = {"version": "2.1.9"}
            lock_path.write_text(json.dumps(lock), encoding="utf-8")
            self.assertFalse(installed_tree_matches(root / "web"))

    def test_platform_mismatch_is_detected(self) -> None:
        self.assertTrue(platform_mismatch({"os": ["win32"]}))

    def test_explicitly_excluded_current_platform_is_mismatch(self) -> None:
        import platform

        system = {"windows": "win32", "darwin": "darwin", "linux": "linux"}.get(
            platform.system().lower(), platform.system().lower()
        )
        self.assertTrue(platform_mismatch({"os": [f"!{system}"]}))

    def test_missing_installed_package_directory_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            (root / "web" / "node_modules" / "vite").rmdir()
            self.assertFalse(installed_tree_matches(root / "web"))

    def test_existing_link_is_accepted_only_when_verified(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            web = root / "web"
            (web / "node_modules").rename(root / "installed")
            (web / "node_modules").symlink_to(root / "installed", target_is_directory=True)
            self.assertTrue(verified_link(web))
            (root / "installed" / ".package-lock.json").write_text("{}", encoding="utf-8")
            self.assertFalse(verified_link(web))

    def test_private_install_is_not_accepted_in_a_secondary_worktree(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            self.assertEqual(destination_status(root / "web", is_primary=False), "private")

    def test_verified_primary_install_can_be_shared_by_other_worktrees(self) -> None:
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            self.make_install(root, {})
            self.assertEqual(destination_status(root / "web", is_primary=True), "primary")


if __name__ == "__main__":
    unittest.main()
