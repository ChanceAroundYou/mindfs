"""From the repo root run .venv/bin/python web/tests/project_router_browser.py [bundle-dir]."""
import sys
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory

from playwright.sync_api import expect, sync_playwright
from project_accent_browser import check_project_accent


def open_workspace(browser, root, width, height, *, headers=False, ordinary=False, theme=False):
    page = browser.new_page(locale="zh-CN", viewport={"width": width, "height": height},
                            has_touch=width < 600, is_mobile=width < 600)
    page.set_default_timeout(6500)
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    css, = root.glob("assets/*.css")
    origin = "https://isolated.invalid/"

    def static_only(route):
        url = route.request.url
        if url.partition("?")[0] == origin:
            route.fulfill(content_type="text/html", body=f"""
            <meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
            <link rel="stylesheet" href="assets/{css.name}">
            <div id="root" style="display:flex;height:100dvh"></div>
            <script type="module" src="./workspace.js"></script>""")
            return
        path = url.removeprefix(origin)
        asset = (root / path).resolve()
        if (path == "workspace.js" or path.startswith("assets/")) and asset.is_relative_to(root) and asset.is_file():
            route.fulfill(path=asset)
        else:
            route.abort()

    page.route("**/*", static_only)
    page.goto(origin + ("?theme" if theme else "?headers" if headers else "?ordinary" if ordinary else ""))
    return page, errors


def verify_ordinary_codex(browser, root, width, height):
    page, errors = open_workspace(browser, root, width, height, ordinary=True)
    trigger = page.locator('button[title*="astra"]').first
    trigger.click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("persistent", exact=True).click()
    trigger.click()
    page.get_by_text("Fast 模式", exact=True).click()
    page.get_by_text("开启", exact=True).click()
    page.locator("[data-composer-input] [contenteditable]").first.click()
    page.keyboard.insert_text("继续")
    page.locator("[data-composer-send]").click()
    page.wait_for_function("writes.length === 1")
    assert page.evaluate("writes[0]") == dict(text="继续", mode="chat", agent="codex", model="astra",
                                              effort="persistent", fast_service="on")
    assert not errors, errors
    page.close()


def verify_default_model(browser, root, width, height):
    page, errors = open_workspace(browser, root, width, height, ordinary=True)
    trigger = page.locator('button[title*="astra"]').first
    trigger.click()
    page.get_by_text("codex", exact=True).click()
    assert page.evaluate("window.preferences === undefined")
    trigger.click()
    page.evaluate("window.delayReset = true")
    page.get_by_role("button", name="默认模型").click()
    page.wait_for_function("window.releaseReset !== undefined")
    assert page.evaluate("preferences") == [dict(agent="codex", model="")]
    # Reopen before the preference write completes, then immediately send.
    trigger = page.locator('button[title^="codex ·"]').first
    trigger.click()
    expect(page.get_by_text("模型", exact=True).locator("..")).to_contain_text("默认模型")
    trigger.click()
    page.locator("[data-composer-input] [contenteditable]").first.click()
    page.keyboard.insert_text("按默认模型继续")
    page.locator("[data-composer-send]").click()
    assert page.evaluate("writes.length") == 0
    page.evaluate("releaseReset()")
    page.wait_for_function("writes.length === 1")
    assert page.evaluate("writes[0]") == dict(text="按默认模型继续", mode="chat", agent="codex",
                                              model="", effort="high", fast_service="off")
    trigger.click()
    expect(page.get_by_text("模型", exact=True).locator("..")).to_contain_text("默认模型")
    # Explicitly pinning the configured model must highlight the named row.
    page.get_by_text("Other", exact=True).click()
    page.wait_for_function("preferences.length === 2")
    assert page.evaluate("preferences[1]") == dict(agent="codex", model="other")
    expect(trigger).to_have_attribute("title", "codex · other")
    trigger.click()
    expect(page.get_by_text("模型", exact=True).locator("..")).to_contain_text("other")
    assert not errors, errors
    page.close()


def verify_rapid_selection(browser, root):
    page, errors = open_workspace(browser, root, 1280, 800, ordinary=True)
    trigger = page.locator('button[title^="codex ·"]').first
    trigger.click()
    page.evaluate("window.delayReset = true")
    page.get_by_role("button", name="默认模型").click()
    page.wait_for_function("window.releaseReset !== undefined")
    trigger.click()
    page.get_by_text("Astra", exact=True).click()
    assert page.evaluate("preferences.length") == 1
    page.evaluate("releaseReset()")
    page.wait_for_function("preferences.length === 2 && snapshot.agents[0].default_model_source === 'user'")
    assert page.evaluate("preferences.map(p => p.model)") == ["", "astra"]
    expect(trigger).to_have_attribute("title", "codex · astra")
    assert not errors, errors
    page.close()


def verify_failed_reset(browser, root):
    page, errors = open_workspace(browser, root, 390, 844, ordinary=True)
    trigger = page.locator('button[title^="codex ·"]').first
    trigger.click()
    page.evaluate("window.delayReset = window.failReset = true")
    page.get_by_role("button", name="默认模型").click()
    expect(trigger).to_have_attribute("title", "codex · 默认模型")
    editor = page.locator("[data-composer-input] [contenteditable]").first
    editor.click()
    page.keyboard.insert_text("保留草稿")
    page.locator("[data-composer-send]").click()
    page.evaluate("releaseReset()")
    expect(trigger).to_have_attribute("title", "codex · astra")
    expect(editor).to_contain_text("保留草稿")
    assert page.evaluate("writes.length") == 0
    assert not errors, errors
    page.close()


def verify_codex_settings(browser, root, width, height):
    page, errors = open_workspace(browser, root, width, height)
    page.get_by_role("button", name="项目对话", exact=True).click()
    trigger = page.locator('fieldset button[aria-expanded]').first
    fast = page.get_by_text("Fast 模式", exact=True)

    # The first turn is still running. Each setting must survive changing the other.
    trigger.click()
    expect(fast.locator("..")).to_contain_text("开启")
    fast.click()
    page.get_by_text("关闭", exact=True).click()
    page.wait_for_function("snapshot.fast_service === 'off'")
    assert page.evaluate("writes[0]") == dict(root="demo", node="local", token="v1",
        action="select_agent", agent="codex", model="astra", fast_service="off")
    assert page.evaluate("snapshot.effort") == "high"
    trigger.click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("persistent", exact=True).click()
    page.wait_for_function("snapshot.effort === 'persistent'")
    assert page.evaluate("snapshot.fast_service") == "off"
    trigger.click()
    expect(fast.locator("..")).to_contain_text("关闭")
    fast.click()
    page.get_by_text("开启", exact=True).click()
    page.wait_for_function("snapshot.fast_service === 'on'")
    assert page.evaluate("snapshot.effort") == "persistent"
    assert page.evaluate("snapshot.stop_message_id") == "m3"
    assert page.evaluate("writes.length") == 3

    # A model change is queued. Effort and FAST must travel with that choice.
    trigger.click()
    page.get_by_text("模型", exact=True).click()
    page.get_by_text("Other", exact=True).click()
    trigger.click()
    page.get_by_text("思考等级", exact=True).click()
    expect(page.get_by_text("persistent", exact=True)).to_have_count(0)
    page.get_by_text("medium", exact=True).click()
    trigger.click()
    expect(fast.locator("..")).to_contain_text("开启")
    fast.click()
    page.get_by_text("关闭", exact=True).click()
    assert page.evaluate("writes.length") == 3
    page.evaluate("""() => {
        snapshot.stop_message_id = "";
        snapshot.messages[2].state = "processed";
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    page.wait_for_function("writes.length === 4 && snapshot.model === 'codex other'")
    assert page.evaluate("writes[3]") == dict(root="demo", node="local", token="v1",
        action="select_agent", agent="codex", model="other", effort="medium", fast_service="off")
    assert not errors, errors
    page.close()


def verify_headers(browser, root, width):
    page, errors = open_workspace(browser, root, width, 844, headers=True)
    page.locator('header .pr-tabs [role="group"]').wait_for()
    controls = page.locator('header h1 button, header button[aria-haspopup="dialog"], header .pr-tabs [role="group"]')
    for theme, scale in (("light", 1.4), ("light", 1), ("dark", 1), ("meadow", 1), ("moss", 1)):
        page.evaluate("t => document.documentElement.dataset.theme = t", theme)
        page.locator('.mindfs-font-scale-region').evaluate(
            "(el, scale) => el.style.setProperty('--mindfs-font-scale', scale)", scale)
        boxes = controls.evaluate_all("""els =>
          els.map(el => {
            const rect = el.getBoundingClientRect(), s = getComputedStyle(el);
            return [rect.height, rect.bottom - el.closest('header').getBoundingClientRect().top,
                    s.backgroundColor, s.borderRadius];
          })""")
        assert len(boxes) == 3 and boxes[0] == boxes[1] == boxes[2], (width, theme, scale, boxes)
        height, _, bg, radius = boxes[0]
        assert (height == 20 if scale == 1 else height > 20) and radius == "6px", boxes
        assert not bg.startswith("rgba") and "/" not in bg and bg != "transparent", boxes
    for button in page.locator('header h1 button, header button[aria-haspopup="dialog"], header .pr-tabs button').all():
        assert button.evaluate("""el => {
          const {x, y, width, height} = el.getBoundingClientRect();
          return [-16, 16].every(dy => el.contains(document.elementFromPoint(x + width/2, y + height/2 + dy)));
        }"""), button.inner_text()
    page.locator('header button[aria-haspopup="dialog"]').click()
    expect(page.get_by_role("dialog")).to_be_visible()
    page.get_by_role("searchbox").press("Escape")
    expect(page.get_by_role("dialog")).not_to_be_visible()
    page.get_by_role("button", name="项目对话", exact=True).click()
    expect(page.locator(".pr-head")).to_be_visible()
    # Include the outside margins so moving whitespace out of summary cannot hide a regression.
    overview_height = page.locator(".pr-head").evaluate("""el => {
        const css = getComputedStyle(el);
        return el.offsetHeight + parseFloat(css.marginTop) + parseFloat(css.marginBottom);
    }""")
    assert overview_height <= (72 if width < 600 else 64), overview_height
    expect(page.locator(".pr-head [role=status], .pr-head [role=alert]")).to_have_count(0)
    expect(page.get_by_text("答复证据不完整")).to_have_count(0)
    page.get_by_role("button", name="任务看板", exact=True).click()
    expect(page.get_by_text("测试看板", exact=True)).to_be_visible()
    # Stress the same controls with an unbroken name. On narrow screens the
    # board actions should move below the project before it becomes a thin column.
    picker = page.locator('header button[aria-haspopup="dialog"]')
    picker.locator("span").first.evaluate("el => el.textContent = 'LongProjectName'.repeat(4)")
    assert picker.evaluate("""button => {
      const bar = button.closest("header").getBoundingClientRect();
      const label = button.querySelector("span"), rect = label.getBoundingClientRect();
      return label.scrollWidth <= label.clientWidth + 1 && rect.top >= bar.top && rect.bottom <= bar.bottom;
    }""")
    if width < 400:
        project = picker.bounding_box()
        tabs = page.locator('header .pr-tabs [role="group"]').bounding_box()
        assert project["width"] > width * .65 and project["y"] + project["height"] <= tabs["y"]
    assert not errors, errors
    page.close()
    print(f"{width}px headers passed")


def verify(browser, root, width, height):
    page, errors = open_workspace(browser, root, width, height)
    page.get_by_role("button", name="项目对话", exact=True).click()
    expect(page.locator(".pr-head")).to_be_visible()
    expect(page.locator(".pr-head [role=status], .pr-head [role=alert]")).to_have_count(0)
    expect(page.get_by_text("答复证据不完整")).to_have_count(0)
    expect(page.get_by_text("已核实启动 run-one", exact=False)).to_be_visible()
    page.wait_for_function("(window.unchangedReads || 0) > 0")
    plan = page.locator(".pr-plan:not(.pr-managed)")
    plan.locator("summary").first.click()
    expect(plan.get_by_text("交付核验")).to_be_visible()
    managed = page.locator(".pr-managed")
    managed.locator("summary").click()
    expect(plan).not_to_have_attribute("open", "")
    entries = managed.locator(".pr-managed-row")
    expect(entries).to_have_count(3)
    rows = managed.locator("li")
    for i, (number, title, status) in enumerate([
        ("#298", "迁移测试", "已完成"),
        ("#300", "确认基线", "待答复"),
        ("#304", "核对附件", "运行中"),
    ]):
        entry = entries.nth(i)
        expect(entry).to_have_attribute("title", title)
        expect(rows.nth(i).locator("[data-status]")).to_have_text(status)
        expect(entry).to_contain_text(number)
    expect(rows.nth(0).locator("button")).to_have_count(1)
    expect(rows.nth(1).locator(".pr-managed-state")).to_have_text("待答复")
    expect(managed).not_to_contain_text("worktree")
    assert rows.evaluate_all("""items => items.every(item =>
        item.offsetHeight <= 33 && item.scrollWidth <= item.clientWidth + 1)""")
    assert managed.evaluate("e => e.scrollWidth <= e.clientWidth + 1")
    name = entries.first.locator(".pr-managed-name")
    name.evaluate("el=>el.textContent='长标题'.repeat(60)")
    assert rows.first.evaluate("e=>e.offsetHeight <= 46 && e.scrollWidth <= e.clientWidth + 1")
    assert name.evaluate("e=>e.clientHeight <= 2 * parseFloat(getComputedStyle(e).lineHeight) + 1")
    expect(page.locator(".pr-managed-row")).to_have_count(3)
    entries.nth(2).locator(".pr-managed-state").click()
    expect(page.locator("body")).to_have_attribute("data-opened", "a")
    assert page.evaluate("openCount") == 1
    assert page.evaluate("writes.length") == 0
    entries.nth(0).focus()
    page.keyboard.press("Enter")
    expect(page.locator("body")).to_have_attribute("data-opened", "c")
    assert page.evaluate("openCount") == 2
    assert page.evaluate("writes.length") == 0
    managed.locator("summary").click()
    page.evaluate("window.firstRequest = {model: snapshot.model, effort: snapshot.effort}")
    page.locator('button[title*="astra"]').click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("medium", exact=True).click()
    # The next event starts while the UI remains pending: capture the server
    # snapshot only after the simulated save has completed.
    page.wait_for_function("writes.length === 1 && snapshot.effort === 'medium'", timeout=3000)
    assert page.evaluate("writes[0]") == dict(root="demo", node="local", token="v1",
        action="select_agent", agent="codex", model="astra", effort="medium")
    assert page.evaluate("snapshot.messages[2].state") == "consumed"
    page.evaluate("""() => {
        window.nextRequest = {model: snapshot.model, effort: snapshot.effort};
        snapshot.stop_message_id = "m4";
        snapshot.messages.push({id:"m4",seq:4,state:"consumed",body:"事件续轮"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    assert page.evaluate("nextRequest") == dict(model="codex astra", effort="medium")
    assert page.evaluate("firstRequest.effort") == "high"
    expect(page.get_by_text("事件续轮")).to_be_visible()
    # Default model also supports immediate changes and restoring its default.
    page.evaluate("""() => {
        Object.assign(snapshot, {model:"codex", effort:"high", token:"v2"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(page.locator('button[title*="astra"]')).to_have_count(0)
    page.locator('fieldset button[aria-expanded]').first.click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("medium", exact=True).click()
    page.wait_for_function("writes.length === 2 && snapshot.effort === 'medium'")
    assert page.evaluate("writes[1]") == dict(root="demo", node="local", token="v2",
        action="select_agent", agent="codex", model="", effort="medium")
    page.evaluate("""() => {
        window.defaultNextRequest = {model: snapshot.model, effort: snapshot.effort};
        snapshot.stop_message_id = "m4b";
        snapshot.messages.push({id:"m4b",seq:5,state:"consumed",body:"默认模型续轮"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    assert page.evaluate("defaultNextRequest") == dict(model="codex", effort="medium")
    expect(page.get_by_text("默认模型续轮")).to_be_visible()
    page.locator('fieldset button[aria-expanded]').first.click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("恢复默认", exact=True).click()
    page.wait_for_function("writes.length === 3 && snapshot.effort === ''")
    assert page.evaluate("writes[2].effort") == ""
    # A rejected stale write is visible and does not alter the server snapshot.
    page.evaluate("window.externalBeforeWrite = {effort: 'medium', token: 'v3'}")
    page.locator('fieldset button[aria-expanded]').first.click()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("high", exact=True).click()
    page.wait_for_function("writes.length === 4")
    expect(page.get_by_text("未能切换项目模型，请核对当前选型。")).to_be_visible()
    expect(page.locator(".pr-head [role=alert]")).to_have_count(0)
    assert page.evaluate("snapshot.effort") == "medium"
    assert page.evaluate("writes[3].token") == "v2"
    # A genuinely different model remains queued and can be cancelled.
    page.locator('fieldset button[aria-expanded]').first.click()
    page.get_by_text("模型", exact=True).click()
    page.get_by_text("Other", exact=True).click()
    expect(page.locator(".pr-head")).not_to_contain_text("下轮使用")
    page.locator('fieldset button[aria-expanded]').first.click()
    expect(page.get_by_text("下轮使用 codex other")).to_be_visible()
    assert len(page.evaluate("writes")) == 4
    page.get_by_role("button", name="取消").click()
    expect(page.get_by_text("下轮使用 codex other")).to_have_count(0)
    page.get_by_text("模型", exact=True).click()
    page.get_by_text("Other", exact=True).click()
    expect(page.locator(".pr-head")).not_to_contain_text("下轮使用")
    page.locator('fieldset button[aria-expanded]').first.click()
    expect(page.get_by_text("下轮使用 codex other")).to_be_visible()
    page.get_by_text("思考等级", exact=True).click()
    page.get_by_text("high", exact=True).click()
    page.locator('fieldset button[aria-expanded]').first.click()
    expect(page.get_by_text("下轮使用 codex other high")).to_be_visible()
    page.locator('fieldset button[aria-expanded]').first.click()
    assert len(page.evaluate("writes")) == 4
    page.evaluate("""() => {
        snapshot.stop_message_id = "";
        snapshot.messages[3].state = "processed";
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    page.wait_for_function("writes.length === 5 && snapshot.model === 'codex other'")
    assert page.evaluate("writes[4]") == dict(root="demo", node="local", token="v3",
        action="select_agent", agent="codex", model="other", effort="high")
    # The next queued choice must be discarded on a binding change.
    page.evaluate("""() => {
        snapshot.stop_message_id = "m5";
        snapshot.messages.push({id:"m5",seq:6,state:"consumed",body:"新回合"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(page.get_by_text("新回合")).to_be_visible()
    page.locator('fieldset button[aria-expanded]').first.click()
    page.get_by_text("模型", exact=True).click()
    page.get_by_text("Astra", exact=True).click()
    page.locator('fieldset button[aria-expanded]').first.click()
    expect(page.get_by_text("下轮使用 codex astra")).to_be_visible()
    page.evaluate("""() => {
        Object.assign(snapshot, {project_id:"p2", session_key:"s2", token:"v4", stage:"切换后",
                                 stop_message_id:"", messages:[]});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(plan.get_by_title("切换后", exact=True)).to_be_visible()
    expect(page.get_by_text("下轮使用 codex astra")).to_have_count(0)
    expect(page.get_by_text("已核实启动 run-one", exact=False)).to_have_count(0)
    expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
    assert len(page.evaluate("writes")) == 5
    page.evaluate("""() => {
        snapshot.stop_message_id = "m6";
        snapshot.messages.push({id:"m6",seq:1,state:"consumed",body:"暂停这轮"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    page.get_by_role("button", name="停止本轮回复").click()
    page.wait_for_function("writes.length === 6")
    assert page.evaluate("writes[5]") == dict(root="demo", node="local", token="v4", action="stop", message_id="m6")
    expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
    expect(page.get_by_text("本轮回复已停止", exact=False)).to_have_count(0)
    send = page.locator("[data-composer-send]")
    editor = page.locator("[data-composer-input] [contenteditable]").first
    editor.click()
    page.keyboard.insert_text("继续核验")
    accent = page.locator('.pr-tabs button[aria-pressed="true"]').evaluate("el => getComputedStyle(el).color")
    expect(page.locator("[data-composer-input]")).to_have_css("border-top-color", accent)
    expect(send).to_have_css("background-color", accent)
    page.evaluate("window.rejectNext = true")
    send.click()
    page.wait_for_function("writes.length === 7")
    expect(editor).to_contain_text("继续核验")
    expect(send).to_be_enabled()
    send.click()
    page.wait_for_function("!!window.deliver")
    assert page.evaluate("writes[6].request_id === writes[7].request_id")
    status = page.get_by_test_id("session-bottom-bar-left").get_by_role("status")
    expect(status).to_have_text("发送中")
    expect(page.get_by_text("本轮回复已停止", exact=False)).to_have_count(0)
    page.evaluate("""() => {
        snapshot.session_status = {agent:"codex", model:"astra", context_window:{totalTokens:27000,modelContextWindow:258400}};
        window.deliver();
    }""")
    expect(status).to_have_text("等待响应")
    right = page.get_by_test_id("session-bottom-bar-right")
    expect(right).to_be_visible()
    height_before = page.get_by_test_id("session-bottom-bar").bounding_box()["height"]
    for activity, expected in [(None, "等待响应"), ("thinking", "思考中"), ("tool", "执行工具中"),
                               (None, "等待响应"), ("generating", "生成中"), ("awaiting", "等待你回答")]:
        page.evaluate("""phase => {
            snapshot.messages.at(-1).state = "consumed";
            snapshot.activity = phase;
            snapshot.messages.at(-1).phase = phase || "waiting";
            snapshot.messages.at(-1).started_at = new Date(Date.now()-9000).toISOString();
            if (phase === "tool") snapshot.tools = {m7:[{id:1,name:"project_inspect",status:"running"}]};
            else if (snapshot.tools) snapshot.tools.m7[0].status = "complete";
            document.dispatchEvent(new Event("visibilitychange"));
        }""", activity)
        expect(status).to_have_text(expected)
        expect(page.locator(".pr-head")).not_to_contain_text("继续核验")
        expect(page.locator(".pr-head")).not_to_contain_text("等待模型响应")
        expect(page.locator(".pr-head [role=status]")).to_have_count(0)
        expect(page.get_by_test_id("session-bottom-bar")).to_have_count(1)
        expect(right).not_to_contain_text(expected)
        expect(right.get_by_test_id("status-context")).to_be_visible()
        for old in ("已接收", "已送达", "等待 Router 答复"):
            expect(page.get_by_text(old, exact=False)).to_have_count(0)
        assert abs(page.get_by_test_id("session-bottom-bar").bounding_box()["height"] - height_before) < 1
    page.evaluate("""() => {
        snapshot.stop_message_id = "";
        Object.assign(snapshot.messages.at(-1), {state:"processed",answer:"验收成功"});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(page.get_by_text("验收成功", exact=True)).to_be_visible()
    expect(status).to_have_count(0)
    expect(page.get_by_test_id("session-status-bar")).to_have_count(1)
    expect(page.get_by_test_id("status-context")).to_contain_text("258K")
    for state, phase, code in [("consumed", "unknown", ""), ("consumed", "unknown", "provider_unavailable"), ("failed", "failed", "empty_reply")]:
        page.evaluate("""([state, phase, failure_code]) => {
            Object.assign(snapshot, {stop_message_id:state==='consumed'?'m8':'',reply_pending:false,activity:'tool'});
            snapshot.messages = [{id:"m8",seq:8,state,phase,failure_code,body:"核对历史 "+phase}];
            document.dispatchEvent(new Event("visibilitychange"));
        }""", [state, phase, code])
        expect(page.get_by_text("核对历史 " + phase, exact=True)).to_be_visible()
        warning = page.get_by_test_id("status-uncertain")
        expect(warning).to_be_visible()
        if code == "provider_unavailable":
            expect(warning).to_have_attribute("title", "网关重试后仍不可用。上轮结果未确认，继续前请先核对原任务的执行记录。")
            warning.tap() if width < 600 else warning.click()
            panel = page.locator("[popover]:popover-open")
            expect(panel).to_contain_text("网关重试后仍不可用")
            assert panel.bounding_box()["width"] <= width
            page.keyboard.press("Escape")
            expect(panel).to_have_count(0)
        expect(page.locator(".pr-head [role=status], .pr-head [role=alert]")).to_have_count(0)
        expect(page.get_by_text("结束等待")).to_have_count(0)
        expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
        expect(status).to_have_count(0)
    page.evaluate("""() => {
        Object.assign(snapshot, {internal_turn:true, stop_message_id:"", reply_pending:false});
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(status).to_have_text("后台有活动")
    expect(page.get_by_test_id("status-uncertain")).to_have_count(0)
    expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
    expect(page.locator(".pr-head [role=status]")).to_have_count(0)
    page.evaluate("""() => {snapshot.internal_turn=false; document.dispatchEvent(new Event("visibilitychange"))}""")
    expect(status).to_have_count(0)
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
            verify_failed_reset(browser, root)
            check_project_accent(browser, root, open_workspace)
            verify_rapid_selection(browser, root)
            for width in (320, 390, 1280):
                verify_headers(browser, root, width)
            for size in [(390, 844), (1280, 800)]:
                verify_default_model(browser, root, *size)
                verify_ordinary_codex(browser, root, *size)
                verify_codex_settings(browser, root, *size)
                verify(browser, root, *size)
            browser.close()
