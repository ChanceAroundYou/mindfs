"""Isolated workspace and delivery checks on the built web component."""
from playwright.sync_api import expect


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


def verify_delivery(browser, root):
    # Each new page starts with a full snapshot; only the transport is simulated.
    for reload in (False, True):
        page, errors = open_workspace(browser, root, 1280, 800)
        page.evaluate("""reload => {
            const original = {id:'u',seq:1,state:'processed',body:'原始请求',answer:'原始答复'};
            const delivery = {id:'d',seq:2,kind:'delivery',state:'processed',body:'',answer:'最终归档反馈',at:'2026-12-31T12:00:00Z',answered_at:'2026-12-31T12:00:01Z'};
            Object.assign(snapshot, {messages:reload ? [delivery] : [], next_before:reload ? 2 : 0,
                stop_message_id:'', reply_pending:false});
            window.readChat = before => ({...snapshot, messages:before ? [original] : snapshot.messages,
                next_before:before ? 0 : snapshot.next_before});
            window.delivery = delivery;
        }""", reload)
        page.get_by_role("button", name="项目对话", exact=True).click()
        if not reload:
            page.evaluate("""() => { snapshot.messages = [delivery]; snapshot.next_before = 2;
                document.dispatchEvent(new Event('visibilitychange')); }""")
        expect(page.get_by_text("最终归档反馈", exact=True)).to_have_count(1)
        expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
        page.get_by_role("button", name="加载更早的对话").click()
        expect(page.get_by_text("原始请求", exact=True)).to_have_count(1)
        expect(page.get_by_text("原始答复", exact=True)).to_have_count(1)
        expect(page.get_by_text("最终归档反馈", exact=True)).to_have_count(1)
        assert not errors, errors
        page.close()


def verify_managed_summary(page):
    managed = page.locator(".pr-managed")
    expect(managed.locator("summary .pr-managed-summary-status")).to_have_text("待答复")
    expect(managed.get_by_test_id("project-ask")).not_to_be_visible()
    managed.locator("summary").click()
    ask = managed.get_by_test_id("project-ask")
    expect(ask).to_be_visible()
    ask.locator("button").click()
    expect(page.locator("body")).to_have_attribute("data-opened", "b")
    # Long facts stay reachable inside the bounded overview.
    ask.locator("button").evaluate("el => el.textContent = '待处理事项'.repeat(300)")
    assert managed.evaluate("el => el.scrollHeight > el.clientHeight")
    managed.locator(".pr-managed-row").last.click()
    expect(page.locator("body")).to_have_attribute("data-opened", "a")
    managed.locator("summary").click()


def verify_long_header_controls(page, picker):
    page.locator("body").evaluate("el => delete el.dataset.chat")
    picker.click()
    expect(page.locator("body")).to_have_attribute("data-chat", "demo:local")
    page.get_by_role("button", name="项目对话", exact=True).click()
    expect(page.locator(".pr-head")).to_be_visible()
    page.get_by_role("button", name="任务看板", exact=True).click()
    expect(page.get_by_text("测试看板", exact=True)).to_be_visible()
