"""Run from repo root with Python Playwright. No application server is started."""
import argparse
import json
import subprocess
from pathlib import Path
from tempfile import TemporaryDirectory

from playwright.sync_api import expect, sync_playwright

from project_router_browser import open_workspace


def snapshot(log, key="CHAT_FIXTURE="):
    raw = next(line.split(key)[1] for line in log.splitlines() if key in line)
    rows = json.loads(raw)
    for i, row in enumerate(rows):
        row.update(id=f"demo-{i}", at=f"2026-12-27T20:{24 + 2*i}:00+08:00",
                   answered_at=f"2026-12-27T20:{24 + 2*i}:12+08:00")
    return rows


def open_chat(browser, bundle, rows):
    page, errors = open_workspace(browser, bundle, 390, 844)
    load_rows(page, rows)
    return page, errors


WATCH_INTERNAL_IDS = """
      window.leaks = [];
      new MutationObserver(records => {
        for (const record of records) for (const node of record.addedNodes) {
          if (/run_demo_297|task_demo/.test(node.textContent)) leaks.push(node.textContent);
        }
      }).observe(document, {subtree:true, childList:true});
"""


def load_rows(page, rows):
    page.evaluate("""rows => {
      Object.assign(snapshot, {stop_message_id:"", messages:rows});
      window.reads = [];
      window.readChat = before => {
        reads.push(before ?? 0);
        const older = snapshot.messages.filter(m => !before || m.seq < before);
        return {...snapshot, messages:older.slice(-30), next_before:older.length > 30 ? older.at(-30).seq : 0};
      };
    }""", rows)
    page.evaluate(WATCH_INTERNAL_IDS)
    page.get_by_role("button", name="项目对话", exact=True).click()


def compare(browser, bundle, rows, out, baseline):
    page, errors = open_chat(browser, bundle, rows)
    expect(page.get_by_text("请总结 #297 的核对结果。")).to_be_visible()
    expect(page.get_by_text("已核对任务记录。", exact=False)).to_be_visible()
    expect(page.locator("[data-user-message-index]")).to_have_count(2 if baseline else 1)
    if baseline:
        internal = page.locator('[data-session-seq="4"]')
        for label in ("编辑消息", "复制消息"):
            expect(internal.get_by_role("button", name=label)).to_be_visible()
        expect(page.get_by_text("run_demo_297")).to_be_visible()
    page.wait_for_timeout(500)
    if out:
        out.mkdir(parents=True, exist_ok=True)
        page.screenshot(animations="disabled", path=out / ("before.png" if baseline else "after.png"))
    if not baseline:
        assert page.evaluate("leaks") == []
        expect(page.locator("[data-session-seq]")).to_have_count(2)
        # Reload preserves router=chat and fetches immediately, before load_rows can run.
        page.add_init_script("""
            const initialRows = %s;
            window.readChat = () => ({...window.snapshot, stop_message_id: "", messages: initialRows});
        """ % json.dumps(rows) + WATCH_INTERNAL_IDS)
        page.reload()
        expect(page.locator("[data-session-seq]")).to_have_count(2)
        assert page.evaluate("leaks") == []
        page.locator(".pr-managed summary").click()
        first = page.locator(".pr-managed-row").first
        expect(first).to_contain_text("确认基线")
        expect(page.locator(".pr-managed li").first.locator("[data-status]")).to_have_text("待答复")
        page.locator(".pr-managed-row").first.click()
        expect(page.locator("body")).to_have_attribute("data-opened", "b")
    assert not errors and page.evaluate("writes") == [], errors
    page.close()
    print("390x844 baseline reproduced" if baseline else "390x844 projection passed")


def direct_input(browser, bundle, rows):
    page, errors = open_chat(browser, bundle, rows)
    expect(page.locator("[data-user-message-index]")).to_have_count(2)
    expect(page.locator("[data-session-seq]")).to_have_count(4)
    expect(page.get_by_text("run_demo_297")).to_be_visible()
    prompt = page.locator("[data-user-message-index='2']")
    expect(prompt).to_contain_text("task_demo")
    expect(prompt.get_by_role("button", name="编辑消息")).to_be_visible()
    assert not errors and page.evaluate("writes") == [], errors
    page.close()
    print("identical user text and direct reply passed")


def exercise_history(browser, bundle):
    # A full page after a gap in raw seq. Question 4 is still waiting on page two.
    rows = [dict(id=f"m{i}", seq=i if i <= 4 else i+30, body=f"问题 {i:02d} · 请核对 #297",
                 state="received" if i == 4 else "processed") for i in range(1, 35)]
    page, errors = open_chat(browser, bundle, rows)
    area = page.locator("[data-mindfs-session-content-width]").locator("..")
    turns = page.locator("[data-session-seq]")
    expect(turns).to_have_count(30)
    page.wait_for_timeout(400)

    def metrics():
        return area.evaluate("e=>[e.scrollTop, e.scrollHeight, e.scrollHeight-e.clientHeight-e.scrollTop]")

    def sync(script):
        page.evaluate("() => {" + script + ";document.dispatchEvent(new Event('visibilitychange'))}")
        page.wait_for_timeout(300)

    assert metrics()[2] <= 2, metrics()
    area.evaluate("e=>e.scrollTop=0")
    page.wait_for_timeout(150)
    older = page.get_by_role("button", name="加载更早的对话")
    older.click()
    expect(turns).to_have_count(34)
    expect(older).to_have_count(0)
    assert 35 in page.evaluate("reads")
    # Keep reading the middle. Internal scheduling updates modify only busy state.
    area.evaluate("e=>e.scrollTop=Math.floor(e.scrollHeight/2)")
    page.wait_for_timeout(250)
    start = metrics()
    anchor = page.locator('[data-session-seq="106"]')
    reading_y = anchor.bounding_box()["y"]
    sync("Object.assign(snapshot,{stop_message_id:'internal',internal_turn:true})")
    assert metrics() == start, (start, metrics())
    expect(page.get_by_role("button", name="停止本轮回复")).to_have_count(0)
    # The actual 1.2 s polling timer sees a visible addition and a late answer.
    page.evaluate("""() => {
      Object.assign(snapshot.messages[3], {answer:"问题 04 的迟到答复", state:"processed"});
      snapshot.messages.push({id:"new",seq:101,state:"processed",body:"请确认结果",answer:"已核实结果"});
    }""")
    expect(turns).to_have_count(37, timeout=7000)
    page.wait_for_timeout(250)
    ids = turns.evaluate_all("els=>els.map(e=>Number(e.dataset.sessionSeq))")
    assert ids == [2, 4, 6, 8, 9] + list(range(70, 130, 2)) + [202, 203], ids
    expect(page.locator('[data-session-seq="9"]')).to_contain_text("问题 04 的迟到答复")
    assert metrics()[2] > 200, metrics()
    assert abs(anchor.bounding_box()["y"] - reading_y) <= 2, (reading_y, anchor.bounding_box())
    mid = metrics()
    sync("Object.assign(snapshot,{stop_message_id:'',internal_turn:false})")
    assert metrics() == mid, (mid, metrics())
    area.evaluate("e=>e.scrollTop=e.scrollHeight")
    page.wait_for_timeout(250)
    sync("snapshot.messages.push({id:'last',seq:130,state:'processed',body:'继续核对',answer:'已完成核对'})")
    expect(turns).to_have_count(39)
    end = metrics()
    assert end[2] <= 2, end
    sync("snapshot.messages.push({id:'blank',seq:132,state:'unverified',body:''})")
    expect(page.locator(".pr-head")).to_be_visible()
    expect(page.locator(".pr-head [role=status], .pr-head [role=alert]")).to_have_count(0)
    expect(page.get_by_text("答复证据不完整")).to_have_count(0)
    expect(turns).to_have_count(39)
    assert page.evaluate("leaks") == [] and not errors and page.evaluate("writes") == [], errors
    print("reading, after poll, bottom [top,height,gap]", start, mid, end, "reads", page.evaluate("reads"))
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--bundle", type=Path)
    parser.add_argument("--log", type=Path)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--baseline", action="store_true")
    args = parser.parse_args()
    log = args.log.read_text() if args.log else subprocess.check_output(
        ["go", "test", "./server/internal/kanban", "-run", "^TestProjectChatVisibility$", "-count=1", "-v"], text=True)
    with TemporaryDirectory() as tmp:
        bundle = args.bundle.resolve() if args.bundle else Path(tmp) / "bundle"
        if not args.bundle:
            subprocess.run(["node", "tests/project-router-browser.mjs", str(bundle)], cwd="web", check=True)
        with sync_playwright() as pw:
            browser = pw.chromium.launch()
            compare(browser, bundle, snapshot(log), args.out, args.baseline)
            if not args.baseline:
                direct_input(browser, bundle, snapshot(log, "DIRECT_FIXTURE="))
                exercise_history(browser, bundle)
            browser.close()
