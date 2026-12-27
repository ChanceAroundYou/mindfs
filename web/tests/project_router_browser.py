"""From the repo root run .venv/bin/python web/tests/project_router_browser.py [bundle-dir]."""
import sys
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory

from playwright.sync_api import expect, sync_playwright


def verify(browser, root, width, height):
    page = browser.new_page(locale="zh-CN", viewport={"width": width, "height": height},
                            has_touch=width < 600, is_mobile=width < 600)
    page.set_default_timeout(6500)
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    css, = root.glob("assets/*.css")
    origin = "https://isolated.invalid/"

    def static_only(route):
        url = route.request.url
        if url == origin:
            route.fulfill(content_type="text/html", body=f"""
            <meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
            <link rel="stylesheet" href="assets/{css.name}">
            <div id="root" style="display:flex;height:100dvh;--pr-accent:#357ad3"></div>
            <script type="module" src="./workspace.js"></script>""")
            return
        path = url.removeprefix(origin)
        asset = (root / path).resolve()
        if (path == "workspace.js" or path.startswith("assets/")) and asset.is_relative_to(root) and asset.is_file():
            route.fulfill(path=asset)
        else:
            route.abort()

    page.route("**/*", static_only)
    page.goto(origin)
    page.get_by_role("button", name="项目对话", exact=True).click()
    expect(page.get_by_text("答复证据不完整")).to_be_visible()
    expect(page.get_by_text("已核实启动 run-one", exact=False)).to_be_visible()
    plan = page.locator(".pr-plan:not(.pr-managed)")
    plan.locator("summary").first.click()
    expect(plan.get_by_text("交付核验")).to_be_visible()
    managed = page.locator(".pr-managed")
    managed.locator("summary").click()
    expect(plan).not_to_have_attribute("open", "")
    entries = managed.locator(".pr-managed-open")
    expect(entries).to_have_count(3)
    assert entries.all_text_contents() == ["确认基线待答复", "核对附件运行中", "迁移测试已完成"]
    assert managed.evaluate("e => e.scrollWidth <= e.clientWidth + 1")
    entries.nth(1).click()
    expect(page.locator("body")).to_have_attribute("data-opened", "a")
    managed.locator("summary").click()
    page.locator('button[title*="astra"]').click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("medium", exact=True).click()
    expect(page.get_by_text("下轮使用 codex astra medium")).to_be_visible()
    assert page.evaluate("writes") == []
    page.evaluate("""() => {
        snapshot.stop_message_id = "";
        Object.assign(snapshot.messages[2], {state:"processed",answer:"原回合答复"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(page.get_by_text("原回合答复")).to_be_visible()
    page.wait_for_function("writes.length === 1")
    assert page.evaluate("writes") == [dict(root="demo", node="local", token="v1",
                                            action="select_agent", agent="codex", model="astra", effort="medium")]
    page.evaluate("""() => {
        snapshot.stop_message_id = "m4";
        snapshot.messages.push({id:"m4",seq:4,state:"consumed",body:"暂停这轮"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    page.get_by_role("button", name="停止本轮回复").click()
    page.wait_for_function("writes.length === 2")
    assert page.evaluate("writes[1]") == dict(root="demo", node="local", token="v1", action="stop", message_id="m4")
    # A pending model preference belongs to this binding only.
    page.locator('button[title*="astra"]').click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("high", exact=True).click()
    expect(page.get_by_text("下轮使用 codex astra high")).to_be_visible()
    page.evaluate("""() => {
        Object.assign(snapshot, {project_id:"p2", session_key:"s2", token:"v2", stage:"切换后",
                                 stop_message_id:"", messages:[]});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(plan.get_by_title("切换后", exact=True)).to_be_visible()
    expect(page.get_by_text("下轮使用 codex astra high")).to_have_count(0)
    expect(page.get_by_text("已核实启动 run-one", exact=False)).to_have_count(0)
    expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
    assert len(page.evaluate("writes")) == 2
    assert not errors, errors
    print(f"{width}x{height} passed")
    page.close()


if __name__ == "__main__":
    with TemporaryDirectory() as tmp:
        root = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(tmp) / "bundle"
        if len(sys.argv) == 1:
            subprocess.run(["node", "tests/project-router-browser.mjs", str(root)],
                           check=True, cwd=Path(__file__).resolve().parents[1])
        with sync_playwright() as pw:
            browser = pw.chromium.launch()
            for size in [(390, 844), (1280, 800)]:
                verify(browser, root, *size)
            browser.close()
