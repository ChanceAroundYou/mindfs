from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path("node_modules/.cache/empty-chat.js")
subprocess.run(["node_modules/.bin/esbuild", "tests/fixtures/empty-chat.tsx", "--bundle",
                "--define:import.meta.env={}", f"--outfile={bundle}", "--log-level=error",
                "--loader:.woff2=file", "--loader:.woff=file", "--loader:.ttf=file"], check=True)

def assert_full_project_names(page):
    headers = page.locator("header")
    assert headers.first.bounding_box()["height"] == 36
    for index in (0, 2, 3, 4):
        header = headers.nth(index)
        badge = header.locator(".project-header-action")
        label = badge.locator("span").first
        assert label.inner_text() == ("AIS" if index == 0 else "连续名称-" + "veryLongProjectName" * 3)
        assert label.evaluate("""el => {
          const rect = el.getBoundingClientRect(), bar = el.closest('header').getBoundingClientRect();
          return el.scrollWidth <= el.clientWidth + 1 && rect.left >= bar.left && rect.right <= bar.right &&
            rect.top >= bar.top && rect.bottom <= bar.bottom;
        }"""), (index, label.inner_text(), label.bounding_box())
        assert header.evaluate("""bar => bar.scrollWidth <= bar.clientWidth + 1 &&
          [...bar.querySelectorAll('button')].every(button => {
            const r = button.getBoundingClientRect();
            return button.contains(document.elementFromPoint(r.x + r.width/2, r.y + r.height/2));
          })"""), index
    headers.first.locator(".project-header-action").click()
    assert page.locator("body").get_attribute("data-target") == "AIS/pc"


with sync_playwright() as pw:
    browser = pw.chromium.launch()
    for width in (320, 390, 1024):
        page = browser.new_page(viewport={"width": width, "height": 950}, locale="zh-CN")
        page.set_default_timeout(4000)
        page.on("pageerror", lambda err: print(err))
        page.set_content('<body style="margin:0"><div id="root" style="height:100vh;display:flex;flex-direction:column"></div></body>')
        page.add_style_tag(path="src/styles/tokens.css")
        page.add_style_tag(path="src/styles/buttons.css")
        page.add_script_tag(path=str(bundle))
        page.locator("header").first.wait_for()
        assert_full_project_names(page)
        title = page.get_by_role("button", name="将 #313")
        assert page.get_by_text("短标题").get_attribute("role") is None
        before = page.get_by_text("短标题").bounding_box()
        title.click()
        popup = page.locator('[id="' + title.get_attribute("aria-controls") + '"]')
        assert popup.inner_text() == title.inner_text()
        box = popup.bounding_box()
        assert box["y"] >= 36 and box["x"] >= 0 and box["x"] + box["width"] <= width
        assert popup.evaluate("el => el.scrollWidth <= el.clientWidth")
        assert page.get_by_text("短标题").bounding_box() == before
        title.click()
        assert not popup.count()
        title.press("Enter")
        assert popup.is_visible()
        page.keyboard.press("Escape")
        assert not popup.count()
        title.click()
        page.get_by_text("Demo project", exact=True).click()
        assert not popup.count()
        assert page.locator("body").get_attribute("data-target") == "demo/pc"
        page.get_by_role("button", name="项目菜单").click()
        files = page.get_by_role("button", name="打开项目文件")
        assert files.bounding_box()["x"] >= 0
        assert "归档" not in page.locator("body").inner_text()
        files.click()
        assert page.locator("body").get_attribute("data-target") == "files-demo/pc"
        chip = page.get_by_role("button", name="worktree", exact=True)
        assert chip.inner_text() == "" and chip.locator("svg").count() == 1
        assert chip.bounding_box()["height"] == page.locator(".mindfs-agent-memory-badge").bounding_box()["height"]
        assert chip.get_attribute("aria-pressed") == "false"
        chip.click()
        assert chip.get_attribute("aria-pressed") == "true"
        assert "新分支" in page.locator("body").inner_text(), page.locator("body").inner_text()
        chip.click()
        assert chip.get_attribute("aria-pressed") == "false"
        page.close()
        print(width, "passed")
    browser.close()
