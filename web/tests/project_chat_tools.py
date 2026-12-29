"""Replay the workspace HTTP responses captured during simulated tool calls."""
import argparse
import json
import subprocess
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

from project_router_browser import open_workspace


def turn(log, key):
    prefix = "TURN_" + key + "="
    data = json.loads(next(line.split(prefix)[1] for line in log.splitlines() if prefix in line))
    for m in data["messages"]:
        m["at"] = f"2026-12-28T01:{52 + m['seq']}:00+08:00"
        if m.get("answer"):
            m["answered_at"] = f"2026-12-28T01:{52 + m['seq']}:09+08:00"
    return {k: data.get(k) for k in ("messages", "tools", "stop_message_id", "internal_turn", "next_before")}


def start(page, data):
    page.evaluate("""data => {
        Object.assign(snapshot, data);
        window.flash = [];
        const watch = new MutationObserver(records => {
          for (const r of records) for (const node of r.addedNodes) {
            if (/task_demo|工具调用|等待响应|已接收|已送达|发送中/.test(node.textContent)
                || node.matches?.('[aria-label="停止本轮回复"]')
                || node.querySelector?.('[aria-label="停止本轮回复"]')) flash.push(node.textContent);
          }
        });
        watch.observe(document.body, {childList:true, subtree:true});
        window.stopWatch = () => watch.disconnect();
    }""", data)
    page.get_by_role("button", name="项目对话", exact=True).click()
    expect(page.locator(".pr-managed")).to_be_visible()


def check(browser, bundle, log, out, baseline):
    page, errors = open_workspace(browser, bundle, 390, 844)
    start(page, turn(log, "PILOT"))
    users = page.locator("[data-user-message-index]")
    tools = page.get_by_text("10 个工具调用", exact=True)
    stop = page.get_by_role("button", name="停止本轮回复")
    waiting = page.get_by_text("等待响应", exact=True)
    receipt = page.get_by_text("已接收，等待结果" if baseline else "已送达", exact=True)
    editor = page.locator('[contenteditable="true"]').first
    expected = int(baseline)
    for item in (users, tools, waiting, receipt, stop):
        expect(item).to_have_count(expected)
    if baseline:
        for label in ("编辑消息", "复制消息"):
            expect(users.get_by_role("button", name=label)).to_be_visible()
    page.wait_for_timeout(450)
    if out:
        out.mkdir(parents=True, exist_ok=True)
        page.screenshot(animations="disabled", path=out / ("tools-before.png" if baseline else "tools-after.png"))
    if baseline:
        print("01:53 reproduced: editable delegation, 10 calls, waiting, receipt and stop")
        assert not errors and not page.evaluate("writes")
        page.close()
        return
    editor.press("ArrowUp")
    expect(editor).to_have_text("")
    assert not page.evaluate("flash")
    page.evaluate("stopWatch()")
    print("internal-only projection passed")
    # Hold a local send and its receipt independently. The optimistic input
    # has the same text as the hidden delegation and a different message ID.
    direct = turn(log, "DIRECT")
    user, = direct["messages"]
    page.evaluate("""id => {
        window.acceptChat = () => new Promise(resolve => { window.ack = () => resolve(id) });
    }""", user["id"])
    editor.fill(user["body"])
    page.locator("[data-composer-send]").click()
    expect(page.get_by_text("发送中", exact=True)).to_be_visible()
    expect(users).to_have_count(1)
    expect(stop).to_have_count(0)
    page.evaluate("ack()")
    # The bottom bar follows the reply, even before polling sees the new row.
    expect(waiting).to_be_visible()
    expect(receipt).to_have_count(0)
    expect(page.get_by_text("已接收", exact=True)).to_have_count(0)
    expect(stop).to_have_count(0)
    expect(users).to_have_count(1)
    expect(tools).to_have_count(0)
    # No visibility event here. Exercise the 1.2 s pending poll.
    page.evaluate("data => Object.assign(snapshot, data)", direct)
    expect(waiting).to_be_visible()
    for item in (users, tools, waiting, stop):
        expect(item).to_have_count(1)
    assert page.evaluate("writes.map(w=>w.action)") == ["message"]
    assert page.evaluate("writes[0].body") == user["body"]
    # Tool status is the only change. The tenth running call must complete.
    title = page.get_by_role("button", name="10 个工具调用")
    expect(title.locator("span[style*=pulse]")).to_have_count(1)
    page.evaluate("""() => {
        snapshot.tools[snapshot.stop_message_id][9].status="complete";
        document.dispatchEvent(new Event("visibilitychange"));
    }""")
    expect(title.locator("span[style*=pulse]")).to_have_count(0)
    # A new pilot is now active. Only the previous user's completed group
    # remains. Expand it to check that no call migrated to the user.
    mixed = turn(log, "MIXED")
    page.evaluate("""data => {
        Object.assign(snapshot, data);
        document.dispatchEvent(new Event("visibilitychange"));
    }""", mixed)
    expect(page.get_by_text("#297 工作流已启动，确认正在执行")).to_be_visible()
    for item in (waiting, stop, receipt, page.get_by_text("发送中", exact=True)):
        expect(item).to_have_count(0)
    expect(users).to_have_count(1)
    expect(tools).to_have_count(1)
    if out:
        page.screenshot(animations="disabled", path=out / "tools-user.png")
    tools.click()
    expect(page.get_by_text("inspect_task", exact=True)).to_have_count(10)
    expect(page.get_by_text("project_inspect", exact=True)).to_have_count(0)
    tools.click()
    editor.press("ArrowUp")
    expect(editor).to_contain_text("task_demo")
    assert not errors, errors
    # The selected workspace restores from the URL before the first effect.
    # Install the mixed snapshot before that first read, not after reload.
    page.add_init_script("window.readChat = () => ({...window.snapshot, ...%s});" % json.dumps(mixed))
    page.reload()
    page.locator(".pr-managed").wait_for()
    expect(users).to_have_count(1)
    expect(tools).to_have_count(1)
    expect(stop).to_have_count(0)
    page.evaluate("""data => {
        window.readChat = undefined;
        Object.assign(snapshot, data);
        document.dispatchEvent(new Event("visibilitychange"));
    }""", turn(log, "DONE"))
    page.wait_for_timeout(300)
    expect(users).to_have_count(1)
    expect(tools).to_have_count(1)
    expect(page.get_by_text("发送中", exact=True)).to_have_count(0)
    expect(page.get_by_text("#297 工作流已启动，确认正在执行")).to_have_count(1)
    assert not errors and not page.evaluate("writes"), errors
    print("local send, receipt, real user tools, mixed turns, input history and reload passed")
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--bundle", required=True, type=Path)
    parser.add_argument("--log", type=Path)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--baseline", action="store_true")
    args = parser.parse_args()
    log = args.log.read_text() if args.log else subprocess.check_output(
        ["go", "test", "./server/internal/api", "-run", "^TestProjectWorkspaceToolVisibility$", "-count=1", "-v"], text=True)
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        check(browser, args.bundle.resolve(), log, args.out, args.baseline)
        browser.close()
