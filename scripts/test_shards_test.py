import unittest
from test_shards import (assign_groups, check_results, effective_cpus, parse_list,
                         quota_cpus, shard_count, shard_process_env, skipped_names, slowest)


class ShardingTest(unittest.TestCase):
    def test_balancing_covers_each_name_exactly_once(self):
        names = ['TestSlow', 'TestFast', 'TestNew', 'ExampleOne']
        groups = assign_groups(names, {'TestSlow': 20, 'TestFast': 1}, 2)
        self.assertEqual(set(sum(groups, [])), set(names))
        self.assertEqual(sum(map(len, groups)), len(names))
        self.assertNotIn('TestFast', groups[0])

    def test_slowest_excludes_skipped_and_nested_cases(self):
        output = ('--- PASS: TestFast (0.20s)\n    --- PASS: TestSlow/nested (9.99s)\n'
                  '--- SKIP: TestOptional (90.00s)\n--- PASS: TestSlow (12.50s)\n')
        self.assertEqual(slowest(output, 1), [('TestSlow', 12.5)])

    def test_list_is_strict(self):
        self.assertEqual(parse_list('TestOne\nExampleTwo\nFuzzThree\n'), ['TestOne', 'ExampleTwo', 'FuzzThree'])
        for data in ['', 'TestOne\nTestOne\n', 'TestOne\nnoise\n']:
            with self.assertRaises(ValueError):
                parse_list(data)

    def test_missing_duplicate_extra_and_failure_are_rejected(self):
        expected = ['TestA', 'TestB']
        output = ('--- PASS: TestA (0.01s)\n    --- SKIP: TestNested (0.00s)\n'
                  '--- SKIP: TestB (0.00s)\n')
        self.assertEqual(check_results(expected, output), (1, 1))
        self.assertEqual(skipped_names(output), ['TestB'])
        for output in ['--- PASS: TestA (0.01s)\n', '--- PASS: TestA (0s)\n--- PASS: TestA (0s)\n--- PASS: TestB (0s)\n', '--- PASS: TestA (0s)\n--- FAIL: TestB (0s)\n', '--- PASS: TestA (0s)\n--- PASS: TestB (0s)\n--- PASS: TestC (0s)\n']:
            with self.assertRaises(ValueError):
                check_results(expected, output)

    def test_cpu_tiers_and_quota_limits(self):
        self.assertEqual([shard_count({}, n) for n in (1, 2, 3, 4, None)], [1, 2, 2, 4, 2])
        self.assertEqual(quota_cpus('200000 100000'), (True, 2))
        self.assertEqual(quota_cpus('50000 100000'), (True, 1))
        self.assertEqual(quota_cpus('max 100000'), (True, None))
        self.assertEqual(quota_cpus('broken'), (False, None))
        self.assertEqual(effective_cpus(8, 12, '250000 100000', True), 2)
        self.assertEqual(effective_cpus(8, None, None, True), 2)
        self.assertEqual(effective_cpus(8, None, 'bad quota', True), 2)
        self.assertEqual(effective_cpus(4, None, 'max 100000', True), 4)
        self.assertEqual(effective_cpus(None, None, '800000 100000', True), None)
        self.assertEqual(effective_cpus(None, 6, None, False), 6)
        self.assertEqual(shard_count({}, effective_cpus(8, None, None, True)), 2)
        self.assertEqual(shard_count({}, effective_cpus(1, None, None, True)), 1)

    def test_shard_overrides_and_process_environment(self):
        self.assertEqual(shard_count({'MINDFS_KANBAN_SHARDS': '4'}, 1), 4)
        self.assertEqual(shard_count({'MINDFS_TEST_SHARDS': '3', 'MINDFS_KANBAN_SHARDS': '4'}, 1), 3)
        self.assertEqual(shard_process_env(4, 2, {'PATH': '/bin'}), {'PATH': '/bin', 'GOMAXPROCS': '2'})
        self.assertEqual(shard_process_env(4, 1, {'PATH': '/bin'}), {'PATH': '/bin'})
        self.assertEqual(shard_process_env(2, 1, {'PATH': '/bin'}), {'PATH': '/bin'})
        self.assertEqual(shard_process_env(4, 1, {'GOMAXPROCS': '6'}), {'GOMAXPROCS': '6'})
        self.assertEqual(shard_process_env(4, 2, {'GOMAXPROCS': '6'}), {'GOMAXPROCS': '6'})


if __name__ == '__main__':
    unittest.main()
