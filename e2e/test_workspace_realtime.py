"""工作台实时更新：真实浏览器里新建任务后，卡片不刷新就出现。

守的是「新建任务」这条：新卡还不在本轮扇出快照里，`applyTaskDetails` 只能更新
已在板上的卡；创建路径必须显式失效一次，否则工作台要等手动刷新（或下一次结构性
事件）才看得到刚建的任务。

真实浏览器验收（隔离实例，不碰真实机器）：
    .venv/bin/python -m pytest e2e/test_workspace_realtime.py -q -p no:cacheprovider
（首次会构建 dist + 后端；已有合适 dist 时加 E2E_SKIP_BUILD=1 复用。）
"""

from __future__ import annotations

import json
import urllib.request

from playwright.sync_api import Page, expect
from playwright.sync_api import TimeoutError as PWTimeout

# 默认语言随 navigator.language 落到 en-US 或 zh-CN，两个都认。
QUICK_LAUNCH = 'button[aria-label="New task"], button[aria-label="新建任务"]'
CREATE_PANEL = '.mindfs-panel-dialog:has([data-testid="run-immediately-toggle"])'
EDITOR = ".token-editor-input"
UNIQUE = "workspace-live-create-probe"


def _post_json(url: str, payload: dict) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=20) as resp:
        return json.loads(resp.read().decode() or "{}")


def _seed_task(api_url: str, user_query: str, root_id: str, name: str) -> dict:
    detail = _post_json(
        f"{api_url}/api/tasks?{user_query}",
        {
            "root_id": root_id,
            "input": "工作台实时更新夹具，不需要执行。",
            "name": name,
            "create_worktree": False,
            "start_immediately": False,
        },
    )
    task = detail.get("task") or {}
    assert task.get("id"), f"创建种子任务失败：{detail}"
    return task


def _reload_workspace(page: Page) -> None:
    page.reload(wait_until="domcontentloaded")
    page.wait_for_selector('[role="tablist"]', timeout=60_000)
    try:
        page.click('button:has-text("Skip tour")', timeout=2_000)
    except PWTimeout:
        pass


def test_workspace_create_card_appears_without_manual_refresh(
    project: dict, authed_page: Page, api_url: str, user_query: str
) -> None:
    root_id = str(project["id"])
    seed_name = "工作台实时-种子任务"
    _seed_task(api_url, user_query, root_id, seed_name)

    page = authed_page
    _reload_workspace(page)

    # 工作台只显示「有任务的项目」，先等种子卡出现，工具栏的「新建任务」才会渲染。
    cards = page.locator("article")
    seed_card = cards.filter(has_text=seed_name).first
    expect(seed_card).to_be_visible(timeout=30_000)
    assert cards.count() >= 1, "种子卡没出现，工作台没渲染出项目组"

    # 第一条：点卡片自带的动作改状态，状态文字就地更新（不刷新）。
    # 先做这步：新建任务后详情面板会自动弹出并盖住板子，点击会被浮层挡住。
    seed_card.get_by_role("button", name="Cancel task").click()
    expect(seed_card).to_contain_text("Cancelled", timeout=10_000)

    # 第二条：**不 reload**，新建任务后板子应即时多出一张卡。
    # 新建的任务默认按项目名起名，所以不按输入文本认卡，只认数量恰好多一张。
    before = cards.count()
    page.locator(QUICK_LAUNCH).first.click()
    page.wait_for_selector(CREATE_PANEL, timeout=15_000)
    editor = page.locator(EDITOR).last
    editor.click()
    page.keyboard.type(UNIQUE)
    page.keyboard.press("Control+Enter")

    page.wait_for_function(
        "([sel, n]) => document.querySelectorAll(sel).length > n",
        arg=["article", before],
        timeout=20_000,
    )
    assert cards.count() == before + 1, f"期望新建后恰好多一张卡，实际 {before} → {cards.count()}"
