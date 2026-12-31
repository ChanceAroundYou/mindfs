"""Opt-in browser workbench smoke in a network namespace with only loopback.

Run inside `unshare --user --map-root-user --net` after enabling lo; set
MINDFS_BROWSER_OFFLINE=1, MINDFS_BROWSER_BINARY and MINDFS_BROWSER_DIST.
The binary and assets must be built from the intended checkout.
"""
import json
import os
from pathlib import Path
import socket
import subprocess
import time

import pytest
from playwright.sync_api import sync_playwright

pytestmark = pytest.mark.skipif(os.getenv("MINDFS_BROWSER_OFFLINE") != "1", reason="explicit offline browser test only")


def test_offline_workbench(tmp_path):
    assert {name for _, name in socket.if_nameindex()} == {'lo'}, 'requires isolated network namespace'
    assert len(Path('/proc/net/route').read_text().splitlines()) == 1, 'network namespace has a route'
    binary = Path(os.environ['MINDFS_BROWSER_BINARY']).resolve(strict=True)
    dist = Path(os.environ['MINDFS_BROWSER_DIST']).resolve(strict=True)
    home = tmp_path / 'home'
    config = home / 'config' / 'mindfs'
    config.mkdir(parents=True)
    (config / 'login.json').write_text(json.dumps({'password': 'isolated-admin-pass'}))
    project = tmp_path / 'project'
    project.mkdir()
    attachment = tmp_path / 'attachment.txt'
    attachment.write_text('isolated browser attachment\n')
    fake_bin = tmp_path / 'bin'
    fake_bin.mkdir()
    fake_claude = fake_bin / 'claude'
    fake_claude.write_text('#!/bin/sh\nexit 1\n')
    fake_claude.chmod(0o755)
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    env = {'HOME': str(home), 'XDG_CONFIG_HOME': str(home / 'config'),
           'XDG_DATA_HOME': str(home / 'data'), 'MINDFS_STATIC_DIR': str(dist),
           'PATH': f'{fake_bin}:/usr/bin:/bin', 'LANG': 'C.UTF-8'}
    with (tmp_path / 'server.log').open('w') as log:
        proc = subprocess.Popen([str(binary), '-serve', '-web-push=false', '-router-agent=claude', '-addr', f'127.0.0.1:{port}'], cwd=project, env=env, stdout=log, stderr=subprocess.STDOUT)
        try:
            with sync_playwright() as pw:
                browser = pw.chromium.launch()
                context = browser.new_context(viewport={'width': 1280, 'height': 800})
                context.tracing.start(screenshots=True, snapshots=True, sources=True)
                page = context.new_page()
                requests = []
                sent_messages = []
                errors = []
                page_errors = []
                failures = []
                sockets = []
                def capture_request(req):
                    requests.append(req.url)
                    if req.method == 'POST' and '/api/project-workspace?' in req.url:
                        payload = req.post_data_json
                        if payload and payload.get('action') == 'message':
                            sent_messages.append(payload)
                page.on('request', capture_request)
                page.on('pageerror', lambda error: page_errors.append(str(error)))
                page.on('console', lambda msg: errors.append(msg.text) if msg.type == 'error' else None)
                page.on('websocket', lambda ws: sockets.append(ws.url))
                page.on('response', lambda response: failures.append([response.status, response.url]) if response.status >= 400 else None)
                for attempt in range(60):
                    try:
                        page.goto(f'http://127.0.0.1:{port}/mindfs/', timeout=2000)
                        break
                    except Exception:
                        if proc.poll() is not None or attempt == 59:
                            raise
                        time.sleep(0.2)
                page.get_by_placeholder('Username').fill('admin')
                page.get_by_placeholder('Password').fill('isolated-admin-pass')
                page.get_by_role('button', name='Sign in').click()
                page.get_by_role('button', name='Open file tree menu').click()
                page.get_by_role('button', name='All settings').click()
                page.get_by_role('button', name='New account').click()
                page.get_by_placeholder('Username').fill('browser-test')
                page.get_by_placeholder('Password').fill('isolated-user-pass')
                page.get_by_role('button', name='Create', exact=True).click()
                page.get_by_role('button', name='New account').wait_for()
                page.get_by_role('button', name='Sign out').click()
                page.get_by_placeholder('Username').fill('browser-test')
                page.get_by_placeholder('Password').fill('isolated-user-pass')
                page.get_by_role('button', name='Sign in').click()
                page.get_by_role('button', name='Open file tree menu').click()
                page.get_by_role('button', name='Add project').click()
                page.get_by_role('button', name='Add local directory').click()
                # The picker starts at HOME; navigate to the sibling test project.
                page.get_by_role('button', name='Parent directory').click()
                page.get_by_role('button', name='project', exact=True).click()
                page.get_by_role('button', name='Add', exact=True).click()
                page.get_by_role('tab', name='Chat', exact=True).click()
                page.get_by_role('button', name='Open project controller chat').click()
                try:
                    page.locator('[contenteditable=true]').first.wait_for(timeout=10000)
                except Exception:
                    page.screenshot(path=str(tmp_path / 'failure.png'))
                    raise AssertionError(page.locator('body').inner_text())
                composer = page.locator('[contenteditable=true]').first
                def send_and_check(message, file, count):
                    composer.fill(message)
                    page.locator('[data-composer-send] + input[type=file]').set_input_files(str(file))
                    page.get_by_role('button', name=f'Remove attachment {file.name}').wait_for()
                    page.locator('[data-composer-send]').click()
                    page.wait_for_function("msg => !document.querySelector('[contenteditable=true]')?.textContent?.includes(msg)",
                                           arg=message, timeout=30000)
                    line = page.locator('[data-user-message-index]').filter(has_text=message)
                    line.wait_for(timeout=30000)
                    assert len(sent_messages) == count, sent_messages
                    body = sent_messages[-1]['body']
                    assert message in body and f'{file.name}]' in body, body
                    reference = next(part for part in body.splitlines() if part.startswith('[file: '))
                    path = reference[len('[file: '):-1]
                    assert line.get_by_title(path, exact=True).inner_text() == file.name
                    return line, path

                row, attachment_path = send_and_check('Browser isolation message 1231', attachment, 1)
                page.reload()
                page.get_by_role('tab', name='Chat', exact=True).click()
                page.get_by_role('button', name='Open project controller chat').click()
                row.wait_for(timeout=30000)
                assert row.get_by_title(attachment_path, exact=True).inner_text() == 'attachment.txt'
                page.screenshot(path=str(tmp_path / 'desktop.png'))
                assert not page_errors, page_errors
                assert not [item for item in failures if item[0] >= 500], failures
                assert not [item for item in failures if '/context-saving' in item[1]], failures
                assert all(url.startswith(f'http://127.0.0.1:{port}/') or url.startswith(f'ws://127.0.0.1:{port}/') for url in requests), requests
                assert sockets and all(url.startswith(f'ws://127.0.0.1:{port}/') for url in sockets), sockets
                assert not page_errors and not errors and not failures, (page_errors, errors, failures)
                context.tracing.stop(path=str(tmp_path / 'desktop-trace.zip'))
                observations = {'desktop': {'console_errors': list(errors), 'page_errors': list(page_errors),
                                            'http_errors': list(failures), 'websockets': list(sockets),
                                            'requests': list(requests)}}
                context.tracing.start(screenshots=True, snapshots=True, sources=True)
                requests.clear()
                errors.clear()
                page_errors.clear()
                failures.clear()
                sockets.clear()
                page.set_viewport_size({'width': 390, 'height': 844})
                page.reload()
                page.get_by_role('tab', name='Chat', exact=True).click()
                page.get_by_role('button', name='Open project controller chat').click()
                row.wait_for(timeout=30000)
                assert row.get_by_title(attachment_path, exact=True).inner_text() == 'attachment.txt'
                mobile = tmp_path / 'mobile.txt'
                mobile.write_text('mobile only attachment\n')
                mobile_row, mobile_path = send_and_check('Mobile workbench message 0101', mobile, 2)
                page.reload()
                page.get_by_role('tab', name='Chat', exact=True).click()
                page.get_by_role('button', name='Open project controller chat').click()
                mobile_row.wait_for(timeout=30000)
                assert mobile_row.get_by_title(mobile_path, exact=True).inner_text() == mobile.name
                assert row.get_by_title(attachment_path, exact=True).inner_text() == attachment.name
                assert len(sent_messages) == 2, sent_messages
                page.screenshot(path=str(tmp_path / 'mobile.png'))
                assert requests, 'mobile viewport must exercise HTTP requests'
                assert all(url.startswith(f'http://127.0.0.1:{port}/') for url in requests), requests
                assert sockets and all(url.startswith(f'ws://127.0.0.1:{port}/') for url in sockets), sockets
                assert not [item for item in failures if item[0] >= 500], failures
                assert not [item for item in failures if '/context-saving' in item[1]], failures
                assert not page_errors and not errors and not failures, (page_errors, errors, failures)
                context.tracing.stop(path=str(tmp_path / 'mobile-trace.zip'))
                observations['mobile'] = {'console_errors': list(errors), 'page_errors': list(page_errors),
                                          'http_errors': list(failures), 'websockets': list(sockets),
                                          'requests': list(requests)}
                (tmp_path / 'browser-observations.json').write_text(json.dumps({
                    'viewports': observations,
                    'sent_message_bodies': [item['body'] for item in sent_messages],
                }, indent=2))
                assert not [url for url in requests if '/context-saving' in url], requests
                assert not page_errors and not errors and not failures, (page_errors, errors, failures)
                browser.close()
        finally:
            proc.terminate()
            proc.wait(timeout=15)
