"""Offline workspace project selection and same-root routing."""
from pathlib import Path
import json
import subprocess
import sys
from playwright.sync_api import sync_playwright


def run(page, width, output):
    page.set_default_timeout(4000)
    page.set_content('<style>body{margin:0}</style><div id="root"></div>')
    page.add_style_tag(path=str(bundle.with_suffix(".css")))
    page.add_script_tag(path=str(bundle))
    mobile = width < 768
    page.locator("article").first.wait_for()
    sessions = page.get_by_test_id("workspace-session-summary")
    assert sessions.count() == 2
    assert sessions.nth(0).locator('svg').count() == 1
    assert not page.get_by_role("heading", name="对话 1").count()
    assert not page.locator("h3").count()
    assert page.get_by_role("heading", name="待处理 3").count() == 1
    for old in ("全部", "进行中", "待处理"):
        assert not page.get_by_role("button", name=old, exact=True).count()
    for theme in ("light", "meadow", "moss", "dark"):
        page.evaluate("theme => document.documentElement.dataset.theme=theme", theme)
        assert sessions.evaluate_all("cards=>cards.every(c=>c.scrollWidth<=c.clientWidth+1 && getComputedStyle(c).borderTopWidth==='1px' && c.clientWidth<=c.parentElement.clientWidth)")
        backgrounds = page.locator('article, [data-testid=workspace-session-summary], [data-testid=workspace-recent-session]').evaluate_all(
            "els => [...new Set(els.map(el=>getComputedStyle(el).backgroundColor))]")
        assert len(backgrounds)==1 and backgrounds[0].startswith('rgb('), (theme, backgrounds)
        if theme == "light":
            assert backgrounds == ["rgb(255, 255, 255)"]
            notice_color = page.get_by_test_id("task-card-attention").first.evaluate("e => getComputedStyle(e).color")
            assert notice_color == "rgb(245, 158, 11)", notice_color
    assert page.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--menu-bg').trim()") == "#0f172a"
    if output:
        page.screenshot(path=output/f"workspace-dark-{width}.png")
    cards = page.locator("article")
    assert len(set(cards.evaluate_all("els=>els.map(e=>e.offsetHeight)"))) == 1
    assert not cards.locator("[data-status], [data-testid=task-card-result]").count()
    assert set(cards.locator("[data-worktree]").evaluate_all("els=>els.map(e=>e.dataset.worktree)")) == {"enabled","none","finished"}
    assert "worktree" not in cards.first.inner_text()
    colors = cards.evaluate_all("""els=>els.map(card=>getComputedStyle(card.querySelector('[data-task-project]')).color)""")
    assert colors[0] == colors[2] and len(set(colors)) == 3
    assert colors[0] == "rgb(52, 109, 206)", colors
    assert page.get_by_test_id("workspace-recent-session").first.get_by_text("MindFS",exact=True).evaluate("e => getComputedStyle(e).color") == colors[0]
    notice = cards.first.get_by_role("button", name="提醒", exact=True)
    assert "测试错误" in notice.get_attribute("title") and "测试告警" in notice.get_attribute("title")
    assert notice.bounding_box()["x"] > cards.first.get_by_role("button").first.bounding_box()["x"]
    assert cards.first.locator("[data-task-project]").bounding_box()["x"] < cards.first.locator("[data-worktree]").bounding_box()["x"]
    recent = page.get_by_test_id("workspace-recent-session")
    assert recent.first.bounding_box()["y"] > sessions.last.bounding_box()["y"]
    assert sessions.first.locator("time").inner_text() and recent.first.locator("time").inner_text()
    if width >= 1800:
        assert len(set(recent.evaluate_all("els=>els.map(e=>e.offsetLeft)"))) == 3
        assert len(set(page.get_by_test_id("workspace-task-grid").last.locator("article").evaluate_all("els=>els.map(e=>e.offsetLeft)"))) >= 3
    notice.click()
    message = page.locator("body").get_attribute("data-notice")
    assert "测试告警" in message and "测试错误" in message, message
    assert not page.locator("body").get_attribute("data-target")
    page.evaluate("document.documentElement.dataset.theme='light'")
    if mobile:
        grids = page.get_by_test_id("workspace-task-grid")
        pair = grids.first.locator("article")
        assert pair.count() >= 2
        first, second = pair.nth(0).bounding_box(), pair.nth(1).bounding_box()
        assert abs(first["y"] - second["y"]) < 1 and second["x"] > first["x"]
        assert pair.evaluate_all("cards=>cards.every(c=>c.scrollWidth<=c.clientWidth+1 && [...c.querySelectorAll('button')].every(b=>b.getBoundingClientRect().right<=c.getBoundingClientRect().right+1))")
    sessions.first.click()
    assert json.loads(page.locator("body").get_attribute("data-target")) == ["awaiting-session", "AIS", "", "pc-wsl"]
    if mobile:
        page.locator('[aria-haspopup=dialog]').click()
    rows = page.get_by_test_id("workspace-project-summary")
    rows.nth(1).wait_for()
    assert page.locator("article").count() == 5
    assert page.evaluate("document.documentElement.scrollWidth<=innerWidth")
    if output and width in (390, 1360):
        page.screenshot(path=output/("workspace-sheet.png" if mobile else "workspace-desktop.png"))
    board = rows.nth(1).locator("..").get_by_test_id("workspace-open-board")
    assert board.locator("path").get_attribute("d") == page.locator('[role="tab"]').nth(1).locator("path").get_attribute("d")
    assert board.evaluate("""b => {
      const group = b.parentElement, chat = b.previousElementSibling;
      const bg = e => getComputedStyle(e).backgroundColor;
      const transparent = "rgba(0, 0, 0, 0)";
      return bg(group) === transparent && bg(chat) === transparent && bg(b) === transparent
        && Math.abs(group.getBoundingClientRect().right - b.getBoundingClientRect().right) < 1
        && b.querySelector("svg").getBoundingClientRect().width >= 18
        && Math.abs(group.getBoundingClientRect().left - group.nextElementSibling.getBoundingClientRect().left)<1
        && group.offsetHeight === 20 && chat.offsetHeight === 20 && b.offsetHeight >= 24
        && chat.offsetLeft + chat.offsetWidth === b.offsetLeft;
    }""")
    assert [row.locator("..").locator("span[aria-hidden=true]").last.inner_text() for row in rows.all()] == [
        "2 个任务 · 0 个会话", "2 个任务 · 1 个会话", "1 个任务 · 1 个会话"]
    def chosen():
        return [i for i,row in enumerate(rows.all()) if row.get_attribute("aria-pressed") == "true"]
    rows.nth(1).dblclick()
    assert chosen() == [1] and cards.count() == 2
    rows.nth(2).click(delay=600)
    assert chosen() == [2] and cards.count() == 1
    rows.nth(1).press("Space")
    assert chosen() == [1, 2]
    rows.first.press("Shift+Enter")
    assert chosen() == [0]
    page.get_by_role("button", name="全选", exact=True).click()
    assert chosen() == [0, 1, 2]
    point=rows.nth(1).bounding_box()
    x=point["x"]+7
    y=point["y"]+4
    page.mouse.move(x, y)
    page.mouse.down()
    page.mouse.move(x, y+16)
    page.wait_for_timeout(560)
    page.mouse.up()
    assert chosen() == [0, 1, 2]
    board.click()
    assert json.loads(page.locator("body").get_attribute("data-target")) == ["AIS", "hasee-wsl"]
    assert chosen() == [0, 1, 2]
    page.get_by_role("button", name="反选", exact=True).click()
    assert not chosen()
    assert cards.count() == 0
    page.get_by_role("button", name="全选", exact=True).click()
    assert chosen() == [0, 1, 2]
    page.get_by_role("button", name="清空", exact=True).click()
    rows.nth(1).click()
    if mobile:
        page.get_by_role("button", name="完成", exact=True).click()
    page.wait_for_function("document.querySelectorAll('article').length===2")
    assert page.get_by_test_id("workspace-session-summary").count() == 1
    assert page.get_by_test_id("workspace-recent-session").count() == 1
    if mobile:
        page.get_by_role("dialog").wait_for(state="hidden")
        if output and width == 390:
            page.screenshot(path=output/"workspace-mobile.png")
    badge = page.locator("button[title*='AIS']:has(svg[width='14'])").first
    assert badge.bounding_box()["height"] == 20
    badge.click()
    assert json.loads(page.locator("body").get_attribute("data-target")) == ["chat", "AIS", "hasee-wsl"]
    if mobile:
        page.locator('[aria-haspopup=dialog]').click()
    rows.nth(2).click()
    assert cards.count() == 3
    rows.nth(1).click()
    page.wait_for_function("document.querySelectorAll('article').length===1")
    assert "物理渲染基准" in page.locator("article").inner_text()
    if width == 390:
        row = rows.nth(1).bounding_box()
        x, y = row["x"] + 7, row["y"] + 9
        page.touchscreen.tap(x,y)
        page.touchscreen.tap(x,y)
        assert chosen() == [1], chosen()
        row = rows.nth(2).bounding_box()
        touch = page.context.new_cdp_session(page)
        touch.send("Input.dispatchTouchEvent", {"type":"touchStart","touchPoints":[{"x":row["x"]+8,"y":row["y"]+6}]})
        page.wait_for_timeout(600)
        touch.send("Input.dispatchTouchEvent", {"type":"touchEnd","touchPoints":[]})
        assert chosen() == [2], chosen()
        touch.detach()
    print(width, "passed")


if __name__ == "__main__":
    bundle = Path("node_modules/.cache/workspace-projects.js")
    subprocess.run(["node_modules/.bin/esbuild", "tests/fixtures/workspace-projects.tsx", "--bundle",
                    "--define:import.meta.env={}", f"--outfile={bundle}", "--log-level=error"], check=True)
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch()
        for width in (1920, 1360, 390, 320):
            tab = browser.new_page(viewport={"width": width, "height": 810}, locale="zh-CN", has_touch=width==390)
            run(tab, width, Path(sys.argv[1]) if len(sys.argv)>1 else None)
            tab.close()
        board = browser.new_page(locale="zh-CN",viewport={"width":320,"height":640})
        board.set_content('<div id="root"></div>')
        board.evaluate("location.hash='board'")
        board.add_style_tag(path=bundle.with_suffix(".css"))
        board.add_script_tag(path=bundle)
        card = board.locator("article")
        assert card.get_by_test_id("task-card-attention").count()==1
        assert "测试告警" not in card.inner_text() and "测试错误" not in card.inner_text()
        for theme, surface in [("light","rgb(255, 255, 255)"), ("dark","rgb(15, 23, 42)")]:
            board.evaluate("t=>document.documentElement.dataset.theme=t",theme)
            assert card.evaluate("el=>getComputedStyle(el).backgroundColor")==surface
            if len(sys.argv)>1:
                card.screenshot(path=Path(sys.argv[1])/f"board-{theme}.png")
        card.get_by_test_id("task-card-attention").click()
        assert "测试告警" in board.locator("body").get_attribute("data-notice")
        assert not board.locator("body").get_attribute("data-target")
        print("board passed")
        browser.close()
