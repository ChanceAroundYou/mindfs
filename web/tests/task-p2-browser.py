"""Isolated real-browser composer check; all data stays in the fixture page."""
import subprocess
from playwright.sync_api import sync_playwright

bundle = subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/task-p2-browser.tsx', '--bundle',
                '--define:import.meta.env={}', '--log-level=error'], check=True, stdout=subprocess.PIPE, text=True).stdout
with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    for width in (360, 1024):
        page = browser.new_page(viewport={'width': width, 'height': 800}, locale='zh-CN')
        errors = []
        page.on('pageerror', lambda error: errors.append(str(error)))
        page.on('console', lambda message: errors.append(message.text) if message.type == 'error' else None)
        page.route('**/*', lambda route: route.abort())
        page.set_content('<div id="root"></div>')
        page.add_script_tag(content=bundle)
        immediate = page.get_by_test_id('run-immediately-toggle').get_by_role('checkbox')
        assert immediate.is_checked()
        page.get_by_test_id('run-immediately-toggle').click()
        assert not immediate.is_checked()
        page.get_by_test_id('task-advanced-controls').click()
        page.get_by_test_id('workflow-selector-trigger').click(timeout=3000)
        menu = page.get_by_test_id('workflow-menu')
        box = menu.bounding_box()
        assert box and box['x'] >= 0 and box['x'] + box['width'] <= width
        page.get_by_test_id('workflow-choice-disabled').click()
        assert page.get_by_test_id('workflow-selector-trigger').get_attribute('data-choice') == 'disabled'
        page.get_by_test_id('fixture-pick-original-version').click()
        assert page.get_by_test_id('workflow-selector-trigger').get_attribute('data-choice') == 'specified'
        page.get_by_test_id('task-advanced-controls').click()
        page.get_by_test_id('task-message-attachment-input').set_input_files({'name': 'fixture.txt', 'mimeType': 'text/plain', 'buffer': b'fixture'})
        page.locator('.token-editor-input').fill('Fixture message')
        page.get_by_test_id('task-message-send').click()
        history = page.get_by_test_id('fixture-history')
        assert 'Fixture message' in history.inner_text()
        assert 'fixture.txt' in history.inner_text()
        assert '"choice":"specified"' in history.inner_text()
        assert '"version":"fixture-flow:v7"' in history.inner_text()
        assert '"startImmediately":false' in history.inner_text()
        page.locator('.token-editor-input').fill('Second message')
        page.get_by_test_id('task-message-send').click()
        assert 'Fixture message' in history.inner_text() and 'Second message' in history.inner_text()
        assert not errors, errors
        print(f'{width}px passed: advanced workflow/version, deferred start, local attachment, send and history')
        page.close()
    browser.close()
