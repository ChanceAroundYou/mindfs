"""Isolated real-browser composer check; all data stays in the fixture page."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path('dist/.browser-fixture/task-p2-browser.js')
bundle.parent.mkdir(parents=True, exist_ok=True)
subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/task-p2-browser.tsx', '--bundle',
                '--define:import.meta.env={}', f'--outfile={bundle}', '--log-level=error'], check=True)
with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    for width in (360, 1024):
        page = browser.new_page(viewport={'width': width, 'height': 800}, locale='zh-CN')
        errors = []
        page.on('pageerror', lambda error: errors.append(str(error)))
        page.on('console', lambda message: errors.append(message.text) if message.type == 'error' else None)
        page.route('**/*', lambda route: route.abort())
        page.set_content('<div id="root"></div>')
        page.add_script_tag(path=str(bundle))
        page.get_by_test_id('task-advanced-controls').click()
        page.get_by_test_id('workflow-selector-trigger').click(timeout=3000)
        menu = page.get_by_test_id('workflow-menu')
        box = menu.bounding_box()
        assert box and box['x'] >= 0 and box['x'] + box['width'] <= width
        page.get_by_test_id('workflow-choice-disabled').click()
        assert page.get_by_test_id('workflow-selector-trigger').get_attribute('data-choice') == 'disabled'
        page.get_by_test_id('task-advanced-controls').click()
        page.get_by_test_id('task-message-attachment-input').set_input_files({'name': 'fixture.txt', 'mimeType': 'text/plain', 'buffer': b'fixture'})
        page.locator('.token-editor-input').fill('Fixture message')
        page.get_by_test_id('task-message-send').click()
        history = page.get_by_test_id('fixture-history')
        assert 'Fixture message' in history.inner_text()
        assert 'fixture.txt' in history.inner_text()
        assert 'disabled' in history.inner_text()
        page.locator('.token-editor-input').fill('Second message')
        page.get_by_test_id('task-message-send').click()
        assert 'Fixture message' in history.inner_text() and 'Second message' in history.inner_text()
        assert not errors, errors
        print(f'{width}px passed: workflow disable, local attachment, send and history')
        page.close()
    browser.close()
