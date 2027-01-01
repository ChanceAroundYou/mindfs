"""Chromium checks against the Go test's isolated real workspace."""
import os
import shutil
import sys
from urllib.parse import urlencode, urlsplit

from playwright.sync_api import expect, sync_playwright

base, root, node = sys.argv[1:4]
mode = sys.argv[4] if len(sys.argv) > 4 else "history"
full = mode in {"real", "complete"}
dispatch = mode in {"dispatch", "real", "complete"}
request_text = "请新建一张普通任务，派一位执行者在本项目 Git 根计算 17 乘 23，把结论与验算式写入 notes.md 并提交；随后独立复核、完成并归档。"
supplement = mode == "real" and os.getenv("MINDFS_TEST_WORKBENCH_SUPPLEMENT") == "1"
if supplement:
    request_text += "首版与补证版均须独立复核。若结论正确但缺少验算式，属于仅缺凭据，请在原任务补证，新版复核通过后才能完成和归档。"
origin = urlsplit(base)
query = urlencode({"view": "board", "root": root, "node": node, "router": "chat"})

with sync_playwright() as playwright:
    browser = playwright.chromium.launch(
        executable_path=shutil.which("chromium"),
        args=["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
    )
    context = browser.new_context(locale="zh-CN", viewport={"width": 1280, "height": 800})
    page = context.new_page()
    before, sent = [], []

    def observe_request(req):
        if req.method == "GET" and "/api/project-workspace" in req.url and "before=" in req.url:
            before.append(req.url)
        if req.method == "POST" and "/api/project-workspace" in req.url and '"action":"message"' in (req.post_data or ""):
            sent.append(req.url)

    def local_only(route):
        parsed = urlsplit(route.request.url)
        if parsed.scheme in {"http", "https"} and (parsed.hostname != origin.hostname or parsed.port != origin.port):
            route.abort()
        else:
            route.continue_()

    def open_chat():
        page.get_by_role("button", name="项目对话", exact=True).wait_for(timeout=30000)
        if not page.locator(".pr-panel:visible").count():
            page.get_by_role("button", name="项目对话", exact=True).click()
        expect(page.get_by_text("合成历史问题 30", exact=True)).to_have_count(1, timeout=30000)

    def assert_exchange():
        expect(page.locator("[data-user-message-index]").get_by_text(request_text, exact=True)).to_have_count(1)
        answer = page.locator(f'[data-session-seq="{answer_seq}"]')
        delivery = page.locator(f'[data-session-seq="{delivery_seq}"]')
        expect(answer).to_have_count(1)
        expect(answer).to_have_text(answer_rendered, use_inner_text=True)
        expect(delivery).to_have_count(1)
        expect(delivery).to_have_text(delivery_rendered, use_inner_text=True)
        assert not page.locator(".pr-panel [data-composer-input] [contenteditable]").first.inner_text().strip()

    page.on("request", observe_request)
    page.route("**/*", local_only)
    response = page.goto(base, wait_until="domcontentloaded")
    try:
        page.locator('input[autocomplete="username"]').wait_for(timeout=10000)
    except Exception:
        print("login page", response.status if response else "no response", page.url, page.locator("body").inner_text()[:2000])
        raise
    page.locator('input[autocomplete="username"]').fill("admin")
    page.locator('input[autocomplete="current-password"]').fill("root-secret")
    page.locator('input[autocomplete="current-password"]').press("Enter")
    page.locator('[role="tablist"]').first.wait_for(timeout=30000)
    skip = page.get_by_role("button", name="跳过引导")
    if skip.count():
        skip.first.click()
    page.goto(base + "?" + query, wait_until="domcontentloaded")
    open_chat()
    if dispatch:
        editor = page.locator(".pr-panel [data-composer-input] [contenteditable]").first
        editor.click()
        page.keyboard.insert_text(request_text)
        page.locator(".pr-panel [data-composer-send]").click()
        user_row = page.locator("[data-user-message-index]").filter(has_text=request_text)
        expect(user_row).to_have_count(1, timeout=30000)
        if full:
            user_seq = int(user_row.get_attribute("data-session-seq"))
            answer_seq = user_seq + 1
            delivery = page.locator(f'[data-session-seq]:not([data-session-seq="{answer_seq}"])').filter(has_text="已完成并归档").filter(has_text="391")
            try:
                expect(delivery).to_have_count(1, timeout=600000 if supplement else 360000 if mode == "real" else 120000)
            except Exception:
                print("last visible project chat:", page.locator(".pr-panel").inner_text())
                raise
            delivery_seq = int(delivery.get_attribute("data-session-seq"))
            assert delivery_seq > answer_seq, "delivery was placed before the answer"
            answer = page.locator(f'[data-session-seq="{answer_seq}"]')
            expect(answer).to_have_count(1)
            answer_rendered, delivery_rendered = answer.inner_text(), delivery.inner_text()
            assert answer_rendered.strip() and delivery_rendered.strip()
        else:
            expect(page.get_by_text("已受理合成乘法交付。", exact=True)).to_have_count(1, timeout=30000)
        assert not editor.inner_text().strip(), "accepted input remained in composer"
    page.get_by_role("button", name="加载更早的对话").click()
    expect(page.get_by_text("合成历史问题 0", exact=True)).to_have_count(1)
    assert before, "no real before history request"
    if full:
        assert_exchange()
    page.reload(wait_until="domcontentloaded")
    open_chat()
    if full:
        assert_exchange()
    page.set_viewport_size({"width": 390, "height": 844})
    page.reload(wait_until="domcontentloaded")
    open_chat()
    if full:
        assert_exchange()
    elif dispatch:
        expect(page.locator("[data-user-message-index]").get_by_text(request_text, exact=True)).to_have_count(1)
        expect(page.locator("[data-session-seq]").get_by_text("已受理合成乘法交付。", exact=True)).to_have_count(1)
    if dispatch:
        assert len(sent) == 1, f"expected one user message request, got {len(sent)}"
    print("real before request, reload and mobile history: passed")
    browser.close()
