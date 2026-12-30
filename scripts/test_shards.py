#!/usr/bin/env python3
"""Run every top-level mindfs workflow test in isolated processes for fast feedback."""
import collections
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parent.parent
PACKAGE = ROOT / 'server/internal/kanban'
HINTS = ROOT / 'scripts/testdata/mindfs-test-durations.json'
NAME = re.compile(r'(?:Test|Example|Fuzz)[A-Za-z0-9_]+')
RESULT = re.compile(r'^--- (PASS|SKIP|FAIL): ((?:Test|Example|Fuzz)[A-Za-z0-9_]+) \(', re.M)


def quota_cpus(cpu_max):
    if not cpu_max:
        return False, None
    try:
        quota, period = cpu_max.split()
        if quota == 'max':
            if int(period) <= 0:
                return False, None
            return True, None
        quota, period = int(quota), int(period)
        if quota <= 0 or period <= 0:
            return False, None
        return True, max(1, quota // period)
    except (ValueError, TypeError):
        return False, None


def effective_cpus(affinity, cpu_count, cpu_max=None, linux=False):
    available = affinity if isinstance(affinity, int) and affinity > 0 else cpu_count
    if not isinstance(available, int) or available < 1:
        available = None
    if not linux:
        return available
    valid, quota = quota_cpus(cpu_max)
    if not valid:
        return min(available, 2) if available is not None else None
    return min(available, quota) if available is not None and quota is not None else available


def detect_cpus():
    try:
        affinity = len(os.sched_getaffinity(0))
    except (AttributeError, OSError):
        affinity = None
    fallback = os.cpu_count() if affinity is None else None
    cpu_max = None
    if sys.platform.startswith('linux'):
        try:
            cpu_max = Path('/sys/fs/cgroup/cpu.max').read_text().strip()
        except (OSError, UnicodeError):
            pass
    return effective_cpus(affinity, fallback, cpu_max, sys.platform.startswith('linux'))


def shard_count(env, cpus):
    raw = env.get('MINDFS_TEST_SHARDS', env.get('MINDFS_KANBAN_SHARDS'))
    if raw is not None:
        count = int(raw)
    elif cpus == 1:
        count = 1
    elif cpus is not None and cpus >= 4:
        count = 4
    else:
        count = 2
    if count < 1 or count > 8:
        raise ValueError('MINDFS_TEST_SHARDS must be between 1 and 8')
    return count


def shard_process_env(cpus, groups, env):
    process_env = dict(env)
    if cpus is not None and cpus >= 4 and groups > 1:
        process_env.setdefault('GOMAXPROCS', '2')
    return process_env


def parse_list(output):
    names = output.splitlines()
    if not names or len(names) != len(set(names)) or any(not NAME.fullmatch(n) for n in names):
        raise ValueError('Go test list is empty, duplicated or has unexpected output')
    return names


def assign_groups(names, hints, count):
    groups, totals = [[] for _ in range(count)], [0.0] * count
    for name in sorted(names, key=lambda n: (-hints.get(n, 0.1), n)):
        index = min(range(count), key=lambda i: (totals[i], len(groups[i]), i))
        groups[index].append(name)
        totals[index] += hints.get(name, 0.1)
    return groups


def check_results(expected, output):
    rows = RESULT.findall(output)
    counts = collections.Counter(name for _, name in rows)
    failed = [name for result, name in rows if result == 'FAIL']
    if set(counts) != set(expected) or any(n != 1 for n in counts.values()) or failed:
        raise ValueError(f'missing={sorted(set(expected)-set(counts))}, extra={sorted(set(counts)-set(expected))}, duplicates={[n for n,v in counts.items() if v != 1]}, failed={failed}')
    return sum(result == 'PASS' for result, _ in rows), sum(result == 'SKIP' for result, _ in rows)


def skipped_names(output):
    return [name for result, name in RESULT.findall(output) if result == 'SKIP']


def slowest(output, limit):
    durations = [(name, float(seconds)) for name, seconds in
                 re.findall(r'^--- PASS: (\w+) \(([0-9]+(?:\.[0-9]+)?)s\)$', output, re.M)]
    return sorted(durations, key=lambda row: -row[1])[:limit]


def main():
    cpus = detect_cpus()
    count = shard_count(os.environ, cpus)
    go = os.environ.get('GO', 'go')
    hints = json.loads(HINTS.read_text())
    if not isinstance(hints, dict) or any(not isinstance(k, str) or not isinstance(v, (int, float)) or not 0 <= v < 3600 for k, v in hints.items()):
        raise ValueError('invalid test duration hints')
    start = time.monotonic()
    with tempfile.TemporaryDirectory(prefix='mindfs-shards-') as temp:
        directory = Path(temp)
        binary = directory / ('mindfs.test.exe' if os.name == 'nt' else 'mindfs.test')
        print('[mindfs] compiling project workflow tests', flush=True)
        subprocess.run([go, 'test', '-c', '-o', str(binary), './server/internal/kanban'], cwd=ROOT, check=True)
        listed = subprocess.run([str(binary), '-test.list=^(Test|Example|Fuzz)'], cwd=PACKAGE, text=True, stdout=subprocess.PIPE, check=True)
        names = parse_list(listed.stdout)
        groups = assign_groups(names, hints, min(count, len(names)))
        process_env = shard_process_env(cpus, len(groups), os.environ)
        running = []
        try:
            for index, group in enumerate(groups):
                path = directory / f'shard-{index + 1}.log'
                log = path.open('w', encoding='utf-8')
                pattern = '^(' + '|'.join(map(re.escape, group)) + ')$'
                process = subprocess.Popen([str(binary), '-test.v', '-test.timeout=20m', '-test.parallel=4', '-test.run=' + pattern], cwd=PACKAGE, stdout=log, stderr=subprocess.STDOUT, env=process_env)
                running.append((index, group, path, log, process))
            print(f'[mindfs] running {len(names)} top-level cases in {len(groups)} isolated processes', flush=True)
            failed = False
            for index, group, path, log, process in running:
                code = process.wait()
                log.close()
                output = path.read_text(errors='replace')
                mismatch = False
                try:
                    passed, skipped = check_results(group, output)
                except ValueError as exc:
                    failed = True
                    mismatch = True
                    print(f'[mindfs] shard {index+1} result mismatch: {exc}', file=sys.stderr)
                    passed = skipped = 0
                if code:
                    failed = True
                print(f'[mindfs] shard {index+1}: passed={passed}, skipped={skipped}, exit={code}', flush=True)
                if skipped:
                    names_skipped = skipped_names(output)
                    print(f'[mindfs] shard {index+1}: skipped top-level tests: {", ".join(names_skipped)}', flush=True)
                for name, seconds in slowest(output, 3):
                    print(f'[mindfs]   {seconds:.2f}s {name}', flush=True)
                if code or mismatch:
                    print(output[-24000:], file=sys.stderr)
            if failed:
                raise RuntimeError('one or more shards failed or missed tests')
        finally:
            for _, _, _, log, process in running:
                if process.poll() is None:
                    process.terminate()
                process.wait()
                if not log.closed:
                    log.close()
    print(f'[mindfs] all {len(names)} top-level cases accounted for in {time.monotonic()-start:.1f}s', flush=True)


if __name__ == '__main__':
    try:
        main()
    except (ValueError, RuntimeError, subprocess.CalledProcessError, OSError) as exc:
        print(f'[mindfs] ERROR: {exc}', file=sys.stderr)
        sys.exit(1)
