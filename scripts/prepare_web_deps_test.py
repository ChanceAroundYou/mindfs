import json
from pathlib import Path
import tempfile
import unittest

from prepare_web_deps import installed_tree_matches, platform_mismatch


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


if __name__ == "__main__":
    unittest.main()
