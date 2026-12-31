import unittest

from scripts.test_web_scope import choose_scope, resolve_base


class ChooseScopeTest(unittest.TestCase):
    def test_test_file_only_uses_changed_test_selection(self):
        self.assertEqual(choose_scope(["web/tests/session-view.test.ts"]), "changed")

    def test_web_source_change_runs_complete_vitest_suite(self):
        self.assertEqual(choose_scope(["web/src/app/session.ts"]), "full")

    def test_source_guard_reader_change_runs_complete_vitest_suite(self):
        self.assertEqual(choose_scope(["web/tests/source-map-fs.mjs"]), "full")

    def test_dependency_or_vitest_config_change_runs_complete_suite(self):
        self.assertEqual(choose_scope(["web/package-lock.json"]), "full")
        self.assertEqual(choose_scope(["web/vitest.config.ts"]), "full")

    def test_untracked_test_is_not_filtered_through_git_changed(self):
        self.assertEqual(choose_scope(["web/tests/new-guard.test.mjs"], untracked=True), "full")

    def test_non_web_changes_skip_vitest(self):
        self.assertEqual(choose_scope(["server/internal/api/handler.go", "README.md"]), "skip")

    def test_default_base_matches_go_affected_tier(self):
        self.assertEqual(resolve_base("", True), "origin/main")
        self.assertEqual(resolve_base("", False), "HEAD")
        self.assertEqual(resolve_base("feature/base", True), "feature/base")


if __name__ == "__main__":
    unittest.main()
