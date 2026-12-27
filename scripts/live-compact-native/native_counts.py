#!/usr/bin/env python3
"""Bounded, local-only native history aggregation; never emits record data."""
import argparse
import datetime as dt
import hashlib
from functools import lru_cache
import json
import os
import stat
import sys
from collections import Counter


def timestamp(value):
    if not isinstance(value, str):
        return None
    try:
        result = dt.datetime.fromisoformat(value.replace('Z', '+00:00'))
        return result if result.tzinfo else None
    except ValueError:
        return None


def belongs(path, project):
    if not isinstance(path, str) or not os.path.isabs(path):
        return False
    return _belongs(path, project)


@lru_cache(maxsize=4096)
def _belongs(path, project):
    try:
        return os.path.commonpath((os.path.realpath(path), project)) == project
    except ValueError:
        return False


def counts_valid(usage):
    return (isinstance(usage, dict) and 'input_tokens' in usage and
            all(isinstance(v, int) and not isinstance(v, bool) and v >= 0
                for v in usage.values()))


def process_file(stream, host, project, start, end, max_line, stats, shared=None):
    shared = shared if shared is not None else {'events': {}, 'messages': {}}
    file_marker = object()
    approved = False
    seen = set()
    messages = shared['messages']
    session_id = None
    previous_snapshot = None
    previous_total = None
    previous_ordinal = None
    segment = 0
    for raw in stream:
        if len(raw) > max_line:
            stats['oversized_records'] += 1
            approved = False
            segment += 1
            previous_total = previous_ordinal = None
            continue
        try:
            obj = json.loads(raw)
        except (ValueError, UnicodeDecodeError, RecursionError):
            stats['invalid_records'] += 1
            approved = False
            segment += 1
            previous_total = previous_ordinal = None
            continue
        if not isinstance(obj, dict):
            stats['invalid_records'] += 1
            approved = False
            continue
        payload = obj.get('payload') if isinstance(obj.get('payload'), dict) else {}
        if host == 'codex' and obj.get('type') == 'session_meta':
            approved = belongs(payload.get('cwd'), project)
            session_id = payload.get('session_id') or payload.get('id')
            previous_snapshot = None
            segment += 1
            previous_total = previous_ordinal = None
        elif host == 'codex' and obj.get('type') == 'turn_context':
            approved = belongs(payload.get('cwd'), project)
        elif host == 'claude' and 'cwd' in obj:
            approved = belongs(obj.get('cwd'), project)
        if host == 'codex' and (obj.get('type') in ('response_item', 'turn_context', 'compacted') or (obj.get('type') == 'event_msg' and payload.get('type') in ('task_started', 'task_complete'))):
            previous_snapshot = None
        if not approved:
            continue
        time = timestamp(obj.get('timestamp'))
        if time is None or not start <= time < end:
            continue
        if host == 'codex':
            if obj.get('type') == 'compacted':
                segment += 1
                previous_total = previous_ordinal = None
                stats['boundaries'] += 1
                continue
            if obj.get('type') != 'event_msg' or payload.get('type') != 'token_count':
                continue
            stats['records'] += 1
            ordinal = obj.get('ordinal')
            if not isinstance(ordinal, int) or isinstance(ordinal, bool):
                ordinal = None
            info = payload.get('info')
            if not isinstance(info, dict) or not counts_valid(info.get('last_token_usage')):
                stats['missing_or_invalid'] += 1
                continue
            total = info.get('total_token_usage')
            if not counts_valid(total):
                stats['missing_or_invalid'] += 1
                continue
            snapshot = hashlib.sha256(json.dumps(info, sort_keys=True, separators=(',', ':')).encode()).digest()
            cross_key = (session_id, obj.get('timestamp'), ordinal, snapshot)
            if isinstance(session_id, str) and session_id and isinstance(obj.get('timestamp'), str) and cross_key in shared['events'] and shared['events'][cross_key] is not file_marker:
                stats['duplicates'] += 1
                continue
            if ordinal is None and previous_snapshot == snapshot:
                stats['duplicates'] += 1
                continue
            if isinstance(session_id, str) and session_id and isinstance(obj.get('timestamp'), str):
                shared['events'][cross_key] = file_marker
            previous_snapshot = snapshot
            if isinstance(ordinal, int) and previous_ordinal is not None and ordinal < previous_ordinal:
                segment += 1
                previous_total = None
                stats['boundaries'] += 1
            # Only exact same event at the same structural position is a duplicate.
            key = (segment, ordinal, hashlib.sha256(json.dumps(obj, sort_keys=True, separators=(',', ':')).encode()).digest())
            if ordinal is not None and key in seen:
                stats['duplicates'] += 1
                continue
            seen.add(key)
            if previous_total is not None and any(total.get(k, -1) < v for k, v in previous_total.items()):
                segment += 1
                stats['boundaries'] += 1
            previous_total = total
            previous_ordinal = ordinal if isinstance(ordinal, int) else None
            stats['unique'] += 1
            if not isinstance(ordinal, int):
                stats['ambiguous_unique'] += 1
        else:
            if obj.get('type') == 'system' and obj.get('subtype') in ('compact_boundary', 'compact'):
                segment += 1
                stats['boundaries'] += 1
            if obj.get('type') != 'assistant':
                continue
            stats['records'] += 1
            msg = obj.get('message')
            session = obj.get('sessionId')
            usage_raw = msg.get('usage') if isinstance(msg, dict) else None
            fields = ('input_tokens', 'output_tokens', 'cache_creation_input_tokens', 'cache_read_input_tokens')
            usage = {k: usage_raw[k] for k in fields if k in usage_raw} if isinstance(usage_raw, dict) else {}
            if not isinstance(msg, dict) or not isinstance(msg.get('id'), str) or not isinstance(session, str) or not session or not msg.get('id') or not counts_valid(usage):
                stats['missing_or_invalid'] += 1
                continue
            # A sidechain is not a proven continuation of the main branch.
            branch = obj.get('isSidechain')
            if not isinstance(branch, bool):
                stats['missing_or_invalid'] += 1
                continue
            key = (session, branch, msg['id'])
            if key not in messages:
                messages[key] = [usage, False]
                stats['unique'] += 1
            elif messages[key][0] == usage:
                stats['duplicates'] += 1
            else:
                if not messages[key][1]:
                    stats['conflicting_messages'] += 1
                messages[key][1] = True
                stats['conflicting_chunks'] += 1


def run(args):
    project = os.path.realpath(args.project)
    root = os.path.realpath(args.root)
    start, end = timestamp(args.start), timestamp(args.end)
    if not os.path.isdir(project) or not os.path.isdir(root) or start is None or end is None or start >= end:
        raise ValueError('invalid project, root, or time interval')
    if min(args.max_files, args.max_bytes, args.max_line) <= 0:
        raise ValueError('limits must be positive')
    stats = Counter()
    total_bytes = 0
    shared = {'events': {}, 'messages': {}}
    # Do not follow directory symlinks or open file symlinks.
    for directory, dirs, files in os.walk(root, followlinks=False):
        dirs[:] = sorted(d for d in dirs if not os.path.islink(os.path.join(directory, d)))
        for name in sorted(files):
            if not name.endswith('.jsonl'):
                continue
            path = os.path.join(directory, name)
            if stats['files_scanned'] >= args.max_files:
                stats['file_limit_reached'] = 1
                return stats
            try:
                fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
                with os.fdopen(fd, 'rb') as f:
                    st = os.fstat(f.fileno())
                    if not stat.S_ISREG(st.st_mode):
                        stats['unreadable_files'] += 1
                        continue
                    if total_bytes + st.st_size > args.max_bytes:
                        stats['byte_limit_reached'] = 1
                        return stats
                    total_bytes += st.st_size
                    stats['files_scanned'] += 1
                    # A bounded readline avoids allocating an oversized record.
                    def lines():
                        remaining = st.st_size
                        while remaining > 0:
                            part = f.readline(min(args.max_line + 1, remaining))
                            remaining -= len(part)
                            if not part:
                                break
                            if len(part) > args.max_line and not part.endswith(b'\n'):
                                while part and not part.endswith(b'\n'):
                                    if remaining <= 0:
                                        break
                                    part = f.readline(min(args.max_line + 1, remaining))
                                    remaining -= len(part)
                                yield b' ' * (args.max_line + 1)
                            else:
                                yield part
                    process_file(lines(), args.host, project, start, end, args.max_line, stats, shared)
            except OSError:
                stats['unreadable_files'] += 1
    return stats


def main():
    class SafeParser(argparse.ArgumentParser):
        def error(self, message):
            self.exit(2, 'invalid arguments\n')
    p = SafeParser(description=__doc__)
    for name in ('project', 'root', 'start', 'end'):
        p.add_argument('--' + name, required=True)
    p.add_argument('--host', required=True, choices=('codex', 'claude'))
    for name in ('max-files', 'max-bytes', 'max-line'):
        p.add_argument('--' + name, type=int, required=True)
    try:
        a = p.parse_args()
        s = run(a)
        result = {k: s[k] for k in ('files_scanned', 'records', 'unique', 'duplicates', 'missing_or_invalid', 'conflicting_chunks', 'conflicting_messages', 'boundaries', 'invalid_records', 'oversized_records', 'unreadable_files', 'file_limit_reached', 'byte_limit_reached')}
        result['association'] = {'status': 'native_only_not_joined'}
        result['ambiguous_native_groups'] = s['conflicting_messages'] + s['ambiguous_unique']
        print(json.dumps(result, sort_keys=True))
    except (ValueError, OSError):
        print('invalid input or inaccessible source', file=sys.stderr)
        return 2
    return 0


if __name__ == '__main__':
    sys.exit(main())
