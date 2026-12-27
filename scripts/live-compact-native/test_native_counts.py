import importlib.util
import io
import json
import os
import tempfile
import unittest
from collections import Counter
from datetime import datetime, timezone

spec = importlib.util.spec_from_file_location('native_counts', os.path.join(os.path.dirname(__file__), 'native_counts.py'))
n = importlib.util.module_from_spec(spec)
spec.loader.exec_module(n)
T = '2026-12-27T12:00:00Z'
START = datetime(2026, 12, 27, tzinfo=timezone.utc)
END = datetime(2026, 12, 28, tzinfo=timezone.utc)


def codex(ordinal, last, total):
    return {'type': 'event_msg', 'ordinal': ordinal, 'timestamp': T, 'payload': {'type': 'token_count', 'info': {'last_token_usage': {'input_tokens': last}, 'total_token_usage': {'input_tokens': total}}}}


def claude(mid, usage, cwd='/project', session='s'):
    return {'type': 'assistant', 'timestamp': T, 'cwd': cwd, 'sessionId': session, 'isSidechain': False, 'message': {'id': mid, 'usage': usage}}


def process(records, host, limit=10000):
    stats = Counter()
    n.process_file((json.dumps(x).encode() for x in records), host, '/project', START, END, limit, stats)
    return stats


class NativeTests(unittest.TestCase):
    def test_codex_same_count_distinct_and_duplicate_and_reset(self):
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project'}}
        a = codex(1, 5, 5)
        s = process([meta, a, a, codex(2, 5, 10), codex(3, 1, 1), codex(4, 2, 3)], 'codex')
        self.assertEqual((s['records'], s['unique'], s['duplicates'], s['boundaries']), (5, 4, 1, 1))

    def test_missing_ordinal_is_ambiguous(self):
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project'}}
        a = codex(1, 5, 5)
        del a['ordinal']
        s = process([meta, a, a], 'codex')
        self.assertEqual((s['unique'], s['ambiguous_unique'], s['duplicates']), (1, 1, 1))

    def test_intervening_request_preserves_same_counts(self):
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project'}}
        a = codex(1, 5, 5)
        del a['ordinal']
        s = process([meta, a, {'type': 'response_item', 'timestamp': T}, a], 'codex')
        self.assertEqual((s['unique'], s['duplicates']), (2, 0))

    def test_claude_chunks_conflict_and_project(self):
        a = claude('one', {'input_tokens': 5})
        s = process([a, a, claude('one', {'input_tokens': 7}), claude('two', {'input_tokens': 5}), claude('three', {'input_tokens': 5}, '/other'), claude('four', {})], 'claude')
        self.assertEqual((s['records'], s['unique'], s['duplicates'], s['conflicting_chunks'], s['conflicting_messages'], s['missing_or_invalid']), (5, 2, 1, 1, 1, 1))

    def test_boundaries_and_oversize_invalidate_scope(self):
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project'}}
        s = process([meta, codex(1, 1, 1), {'x': 'x' * 1000}, codex(2, 1, 2), meta, codex(3, 1, 3)], 'codex', 500)
        self.assertEqual((s['unique'], s['oversized_records']), (2, 1))

    def test_deep_invalid_json_is_aggregated(self):
        s = Counter()
        n.process_file([b"[" * 2000 + b"]" * 2000], 'codex', '/project', START, END, 10000, s)
        self.assertEqual(s['invalid_records'], 1)

    def test_same_time_same_count_different_ordinal_not_copy(self):
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project', 'id': 'session'}}
        s = process([meta, codex(1, 5, 5), codex(2, 5, 5)], 'codex')
        self.assertEqual((s['unique'], s['duplicates']), (2, 0))

    def test_invalid_required_input_and_ordinal(self):
        self.assertFalse(n.counts_valid({'output_tokens': 1}))
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project'}}
        a = codex('invalid', 5, 5)
        s = process([meta, a], 'codex')
        self.assertEqual(s['ambiguous_unique'], 1)

    def test_cross_file_copy_and_conflict(self):
        shared = {'events': {}, 'messages': {}}
        stats = Counter()
        def feed(rows, host):
            n.process_file((json.dumps(x).encode() for x in rows), host, '/project', START, END, 10000, stats, shared)
        meta = {'type': 'session_meta', 'payload': {'cwd': '/project', 'session_id': 'session'}}
        feed([meta, codex(1, 5, 5)], 'codex')
        feed([meta, codex(1, 5, 5)], 'codex')
        feed([claude('one', {'input_tokens': 1})], 'claude')
        feed([claude('one', {'input_tokens': 1}), claude('one', {'input_tokens': 2})], 'claude')
        self.assertEqual((stats['unique'], stats['duplicates'], stats['conflicting_messages']), (2, 2, 1))

    def test_bounded_and_no_data_in_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            project = os.path.join(tmp, 'project')
            os.mkdir(project)
            with open(os.path.join(tmp, 'a.jsonl'), 'w') as f:
                f.write(json.dumps(claude('SECRET_IDENTIFIER', {'input_tokens': 1}, project)) + '\n')
            class A:
                host='claude'; root=tmp; start=T; end='2026-12-28T00:00:00Z'; max_files=1; max_bytes=100000; max_line=10000
            A.project = project
            s = n.run(A)
            self.assertEqual(s['unique'], 1)
            self.assertNotIn('SECRET_IDENTIFIER', json.dumps(s))
            A.max_bytes = 1
            self.assertEqual(n.run(A)['byte_limit_reached'], 1)

if __name__ == '__main__':
    unittest.main()
