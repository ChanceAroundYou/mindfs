"""Offline Chromium integration checks. Run from web with the project's Playwright Python."""
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess
from urllib.parse import parse_qs, urlsplit
from playwright.sync_api import sync_playwright


def run(page, script, width):
    page.set_default_timeout(4000)
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.route("**/*", lambda route: route.fulfill(
        status=200, content_type="text/html", body='<div id="root"></div>'
    ) if route.request.is_navigation_request() else route.abort())
    page.goto("https://fixture.invalid/?root=AIS&node=pc&session=s&view=chat")
    for style in ("tokens", "shell", "themeDark", "themeMeadow", "themeMoss"):
        page.add_style_tag(path=f"src/styles/{style}.css")
    page.add_script_tag(path=str(script))

    def check(expected):
        page.wait_for_function("e=>document.querySelector('#route')?.textContent===e", arg=expected)
        assert not errors, errors
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), width

    tabs = page.get_by_role("tab")
    check("pc/chat/")
    bar = page.get_by_role("tablist")
    assert tabs.count() == 4
    assert bar.bounding_box()["height"] <= 46, bar.bounding_box()
    assert tabs.evaluate_all("ts=>ts.every(t=>t.clientHeight>=44 && t.clientWidth>=44 && t.scrollWidth<=t.clientWidth)")
    page.evaluate("document.documentElement.style.setProperty('--mindfs-safe-area-bottom','18px')")
    assert page.locator("nav").bounding_box()["height"] == bar.bounding_box()["height"] + 18
    page.evaluate("document.documentElement.style.removeProperty('--mindfs-safe-area-bottom')")
    tabs.nth(0).click()
    tabs.nth(1).click()
    page.locator("#task").click()
    check("pc/board/t")
    tabs.nth(3).click()
    project = page.locator("h1 button").first
    assert project.inner_text() == "AIS"
    assert "AIS" in project.get_attribute("aria-label")
    assert project.locator("svg").bounding_box()["width"] <= 14
    project.click()
    check("pc/board/")
    assert page.locator("output").inner_text() == "chat"
    picker = page.locator("[aria-haspopup=dialog]")
    assert picker.inner_text() == "AIS"
    assert picker.locator("svg").count() == 1
    picker.click()
    dialog = page.get_by_role("dialog")
    box = dialog.bounding_box()
    assert box["x"] >= 8 and box["x"] + box["width"] <= width - 8
    if width < 480:
        assert abs(box["x"] - (width - box["x"] - box["width"])) <= 1
    search = dialog.locator("input[type=search]").bounding_box()
    assert search["x"] >= box["x"] and search["x"] + search["width"] <= box["x"] + box["width"]
    current = dialog.locator('button[aria-current="true"]')
    assert current.inner_text() == "AIS" and current.locator("svg").count() == 1
    assert int(current.evaluate("e=>getComputedStyle(e).fontWeight")) >= 600
    for theme in ("light", "dark", "meadow", "moss"):
        page.evaluate("t=>document.documentElement.dataset.theme=t", theme)
        assert page.get_by_role("dialog").evaluate("e=>getComputedStyle(e).backgroundColor.startsWith('rgb(')"), theme
    previous_url = page.url
    page.evaluate("history.back()")
    page.get_by_role("dialog").wait_for(state="hidden")
    page.wait_for_url(previous_url)
    check("pc/board/")
    picker.click()
    page.locator("input[type=search]").fill("hasee")
    assert page.locator("section button").count() == 1
    page.locator("section button").click()
    check("hasee/board/")
    assert page.locator("output").inner_text() == "chat"
    for expected in ["pc/board/", "pc/chat/", "pc/board/t", "pc/board/", "pc/workspace/", "pc/chat/"]:
        page.go_back()
        check(expected)
    page.go_forward()
    check("pc/workspace/")
    # Simulate a warm Android task tap and its native pending-session slot.
    task_id = "task_5023faed6bce833d"
    calls = []
    def task_reply(route):
        query = parse_qs(urlsplit(route.request.url).query)
        calls.append((query.get("root"), query.get("task_id")))
        route.fulfill(json={"items": [{"task": {"id": task_id, "root_id": "mindfs"},
                                      "events": [{"id": "finished"}]}]})
    page.route("**/api/tasks?*", task_reply)
    page.go_back()
    check("pc/chat/")
    before = page.url
    page.evaluate("""id => {
        const detail = {rootId: "mindfs", nodeId: "local", sessionKey: "task:" + id};
        let pending = JSON.stringify(detail);
        window.MindFSReplyPoller = {takePendingSession() {
            const value = pending; pending = ""; return value;
        }};
        window.dispatchEvent(new CustomEvent("mindfs:open-reply-session", {detail}));
    }""", task_id)
    check("pc/chat/" + task_id)
    assert page.locator("#result").inner_text() == "finished"
    assert page.evaluate("window.MindFSReplyPoller.takePendingSession()") == ""
    assert calls == [(["mindfs"], [task_id])], calls
    page.go_back()
    check("pc/chat/")
    assert page.url == before, page.url
    print(width, "passed")


if __name__ == "__main__":
    with TemporaryDirectory() as temp, sync_playwright() as playwright:
        bundle = Path(temp) / "navigation.js"
        subprocess.run(["node_modules/.bin/esbuild", "tests/fixtures/navigation.tsx", "--bundle",
                        "--define:import.meta.env={}", f"--outfile={bundle}", "--log-level=error"], check=True)
        browser = playwright.chromium.launch()
        for size in (320, 360, 390, 1024):
            tab = browser.new_page(viewport={"width": size, "height": 760})
            run(tab, bundle, size)
            tab.close()
        browser.close()
