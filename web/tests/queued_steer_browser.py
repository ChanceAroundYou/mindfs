"""Exercise the icon-only queue action at phone and desktop widths."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path('node_modules/.cache/queued-steer-browser.js')
subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/chat-steer.tsx', '--bundle',
                '--define:import.meta.env={}', f'--outfile={bundle}', '--log-level=error'], check=True)
with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    for width in (320, 390, 1024):
        page = browser.new_page(viewport={'width': width, 'height': 800}, locale='zh-CN')
        page.set_content('<div id="root"></div>')
        page.add_script_tag(path=str(bundle))
        button = page.get_by_test_id('queued-message-steer')
        assert button.get_attribute('aria-label') == '本轮追加'
        assert button.inner_text() == '' and button.locator('svg').count() == 1
        labels = page.get_by_test_id('queued-message-actions').locator('button').evaluate_all('(buttons) => buttons.map(button => button.getAttribute("aria-label"))')
        assert labels == ['编辑排队消息', '删除排队消息', '本轮追加', '打断当前回复并发送这条排队消息']
        box = button.bounding_box()
        assert box['width'] == 28 and box['height'] == 28
        button.click()
        assert page.get_by_test_id('queued-message-steer').count() == 0
        page.locator('#batch').click()
        assert button.get_attribute('aria-label') == '工具结束时引导'
        button.press('Enter')
        assert page.get_by_test_id('queued-message-steer').count() == 0
        page.locator('#unsupported').click()
        assert page.get_by_test_id('queued-message-steer').count() == 0
        interrupt = page.get_by_role('button', name='打断当前回复并发送这条排队消息')
        assert interrupt.count() == 1
        assert interrupt.locator('svg path[fill="currentColor"]').count() == 2
        assert interrupt.get_attribute('title') == '打断当前回复并发送这条排队消息'
        labels = page.get_by_test_id('queued-message-actions').locator('button').evaluate_all('(buttons) => buttons.map(button => button.getAttribute("aria-label"))')
        assert labels == ['已排队，当前回合结束后自动发送。', '编辑排队消息', '删除排队消息', '打断当前回复并发送这条排队消息']
        page.locator('#agy').click()
        bubble = page.locator('[data-row="steer:1:m:q"]')
        bubble.wait_for()
        assert page.get_by_test_id('queued-message-content').count() == 0
        assert page.locator('#timeline').inner_text() == 'original之前😀queued content之后'
        original = bubble.element_handle()
        page.locator('#agy-receipt').click()
        assert bubble.count() == 1 and original.evaluate('(node) => node.isConnected')
        assert page.locator('#timeline').inner_text() == 'original之前😀queued content之后'
        page.close()
        print(width, 'passed')
    browser.close()
