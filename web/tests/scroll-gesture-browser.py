from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path('node_modules/.cache/scroll-gesture-browser.js')
subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/scroll-gesture.tsx', '--bundle', '--define:import.meta.env={}', f'--outfile={bundle}', '--log-level=error'], check=True)
with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    for width in (320, 1024):
        page = browser.new_page(viewport={'width': width, 'height': 800})
        page.set_content('<div id="root"></div>')
        page.add_script_tag(path=str(bundle))
        button = page.get_by_role('button', name='latest', exact=True)
        task_button = page.get_by_role('button', name='task latest', exact=True)
        button.click()
        assert page.locator('output').inner_text() == 'latest'
        button.press('ArrowUp')
        assert page.locator('output').inner_text() == 'turn'
        box = button.bounding_box()
        x, y = box['x'] + box['width']/2, box['y'] + box['height']/2

        # A stationary long press is still the ordinary jump-to-bottom click.
        page.mouse.move(x, y)
        page.mouse.down()
        assert button.locator('.mindfs-jump-turn-hint').count() == 1
        page.wait_for_timeout(150)
        page.mouse.up()
        assert page.locator('output').inner_text() == 'latest'

        # A vertical drag returns to the current turn and suppresses its synthetic click.
        page.mouse.move(x, y)
        page.mouse.down()
        assert button.locator('.mindfs-jump-turn-hint').count() == 1
        page.mouse.move(x, y - 45, steps=4)
        page.mouse.up()
        assert page.locator('output').inner_text() == 'turn'

        # The pointer-click guard must not consume a following keyboard activation.
        button.press('Enter')
        assert page.locator('output').inner_text() == 'latest'
        button.press('ArrowUp')
        assert page.locator('output').inner_text() == 'turn'

        # Horizontal movement never activates the turn gesture.
        page.mouse.move(x, y)
        page.mouse.down()
        page.mouse.move(x + 45, y, steps=4)
        page.mouse.up()
        assert page.locator('output').inner_text() == 'turn'

        # Cancellation after movement clears the hint and cannot activate a turn.
        page.mouse.move(x, y)
        page.mouse.down()
        page.mouse.move(x, y - 20, steps=2)
        button.dispatch_event('pointercancel', {'pointerId': 1, 'pointerType': 'mouse'})
        page.mouse.up()
        assert button.locator('.mindfs-jump-turn-hint').count() == 0
        assert page.locator('output').inner_text() == 'turn'

        # Lost capture while dragging cancels the pending turn as well.
        page.mouse.move(x, y)
        page.mouse.down()
        page.mouse.move(x, y - 20, steps=2)
        button.dispatch_event('lostpointercapture', {'pointerId': 1, 'pointerType': 'mouse'})
        page.mouse.up()
        assert button.locator('.mindfs-jump-turn-hint').count() == 0
        assert page.locator('output').inner_text() == 'turn'

        # Task detail has no gesture handler and retains its plain click behavior.
        task_button.click()
        assert page.locator('output').inner_text() == 'task latest'
        page.close()
    browser.close()
