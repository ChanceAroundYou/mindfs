import unittest
from test_shards import assign_groups, parse_list, check_results, slowest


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
        self.assertEqual(check_results(expected, '--- PASS: TestA (0.01s)\n--- SKIP: TestB (0.00s)\n'), (1, 1))
        for output in ['--- PASS: TestA (0.01s)\n', '--- PASS: TestA (0s)\n--- PASS: TestA (0s)\n--- PASS: TestB (0s)\n', '--- PASS: TestA (0s)\n--- FAIL: TestB (0s)\n', '--- PASS: TestA (0s)\n--- PASS: TestB (0s)\n--- PASS: TestC (0s)\n']:
            with self.assertRaises(ValueError):
                check_results(expected, output)


if __name__ == '__main__':
    unittest.main()
