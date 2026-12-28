"""Check the real composer with a long, scrollable queue."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path('node_modules/.cache/composer-queue-order.js')
subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/composer-queue-order.tsx', '--bundle',
                '--define:import.meta.env={}', f'--outfile={bundle}', '--log-level=error'], check=True)
with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    for width in (320, 390, 1024):
        page = browser.new_page(viewport={'width': width, 'height': 800}, locale='zh-CN')
        page.route('**/*', lambda route: route.abort())
        page.set_content('<div id="root"></div>')
        page.add_style_tag(path='src/styles/tokens.css')
        page.add_script_tag(path=str(bundle))
        queue = page.get_by_test_id('queued-message-row').first
        chips = page.get_by_text('Plan', exact=True)
        editor = page.locator('[data-composer-input]')
        queue.wait_for()
        assert queue.bounding_box()['y'] < chips.bounding_box()['y'] < editor.bounding_box()['y']
        parent = queue.locator('..')
        assert parent.evaluate('e=>e.scrollHeight > e.clientHeight')
        queue.get_by_role('button', name='编辑').click()
        queue.locator('input').fill('已修改')
        queue.get_by_role('button', name='保存').click()
        assert '已修改' in queue.inner_text()
        queue.get_by_role('button', name='删除').click()
        assert page.get_by_test_id('queued-message-row').count() == 5
        assert chips.bounding_box()['y'] < editor.bounding_box()['y']
        page.close()
        print(width, 'passed')
    browser.close()
