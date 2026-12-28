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
        button = page.get_by_role('button', name='latest')
        button.click()
        assert page.locator('output').inner_text() == 'latest'
        box = button.bounding_box()
        x, y = box['x'] + box['width']/2, box['y'] + box['height']/2
        page.mouse.move(x, y)
        page.mouse.down()
        assert button.locator('.mindfs-jump-turn-hint').count() == 1
        page.mouse.move(x, y - 45, steps=4)
        page.mouse.up()
        assert page.locator('output').inner_text() == 'turn'
        button.press('Enter')
        assert page.locator('output').inner_text() == 'latest'
        button.press('ArrowUp')
        assert page.locator('output').inner_text() == 'turn'
        page.close()
    browser.close()
