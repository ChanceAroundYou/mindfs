"""对话式任务系统端到端测试（Playwright + pytest）（G-WTQ 最终契约）。

跑法（与其它 e2e 用例一致，刻意不进常规门禁）：

    .venv/bin/python -m pytest e2e/test_conversation_task.py -v -p no:cacheprovider

覆盖范围：

- ``test_conversation_task_full_flow``：输入框契约 —— task-message-input 渲染在
  详情面板里、workflow 选择器可切到「禁用」、发送键随内容启用/禁用；发送后留言
  进队列（queued-message）或被消费进转录（transcript-message-user），旧活动流
  testid（activity-*）全部退役。
- ``test_legacy_task_no_stages_card``：历史阶段任务不再渲染阶段卡 ——
  legacy-summary-reply / legacy-stages-collapsible / legacy-stage-row 这套 UI 已
  从 web 整体移除，详情面板一律渲染对话流（conversation-view）。

契约迁移注记（G-WTQ，2026-12-22）
----------------------------------
旧版此文件钉的是 task_activities 活动流 UI：activity-input / activity-send /
activity-user / activity-agent / activity-footer / activity-status testid，以及
「workflow_choice=disabled → agent_reply 停在 pending、不依赖真实 Agent」的回合
形状。这套已整体退役：对话面现在是 message_queue（queued-message /
transcript-message-user|assistant）+ Router 会话转录；disabled 走 beginBuiltInRun
真派发 agent。回复往返在隔离 pytest 实例（无可用 agent）里完不成，由带 agent 的
脚本钉住（``test_task_router_r0`` / ``test_task_router_coordinate_*`` /
``test_task_prompt_cards_iso``）。

数据准备说明
------------
复用 ``conftest.py`` 的隔离后端（临时 ``XDG_CONFIG_HOME``、随机端口、``e2e_test``
账户），不碰本机 7331 的真实服务。

任务创建不再接受 stages（对话模型：name + 首条留言）；历史阶段任务改为直接向
隔离库写 ``task_stages_json`` 播种 —— 这是**测试夹具**，不修改任何产品代码。
前端已无 ``hasLegacyStages`` 分支，也不再需要「把 stages_json 清成 [] 模拟新任务」
的夹具。
"""

from __future__ import annotations

import json
import sqlite3
import time
import urllib.parse
import urllib.request
from pathlib import Path

import pytest
from playwright.sync_api import Page

BOARD_TAB = "Board"
PANEL_DIALOG = ".mindfs-panel-dialog"
PANEL_OVERLAY = ".mindfs-panel-overlay"

COMPOSER = '[data-testid="task-message-input"]'
SEND = '[data-testid="task-message-send"]'

DEFAULT_STAGES = [
    {
        "name": "准备",
        "role": "user",
        "auto_advance": True,
        "prompt_template": "",
    },
    {
        "name": "执行",
        "role": "agent",
        "auto_advance": False,
        "agent": "claude",
        "model": "sonnet",
        "prompt_template": "{previous_input}",
    },
]


# ── HTTP / DB 夹具辅助 ──────────────────────────────────────────────────────


def _post_json(url: str, payload: dict) -> dict:
    request = urllib.request.Request(
        url,
        data=json.dumps(payload).encode("utf-8"),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(request, timeout=30) as response:
        return json.loads(response.read().decode("utf-8"))


def _task_db_path(config_dir: Path, root_id: str) -> Path:
    roots_path = config_dir / "mindfs" / "roots.json"
    roots = json.loads(roots_path.read_text(encoding="utf-8"))
    for root in roots.get("roots", []):
        if str(root.get("id")) == root_id:
            return Path(str(root["db_path"]))
    raise AssertionError(f"root {root_id} not found in {roots_path}")


def _seed_legacy_stages(config_dir: Path, root_id: str, task_id: str, stages: list) -> None:
    """把历史阶段快照直接写进隔离库（创建 API 已不接受 stages）。"""
    db_path = _task_db_path(config_dir, root_id)
    with sqlite3.connect(db_path) as conn:
        conn.execute(
            "UPDATE tasks SET task_stages_json = ? WHERE id = ?",
            (json.dumps(stages, ensure_ascii=False), task_id),
        )
        conn.commit()


def _show_board(page: Page) -> None:
    page.get_by_role("button", name=BOARD_TAB).click()
    page.wait_for_selector('[data-onboarding="task-refresh"]', timeout=10_000)


def _open_task(page: Page, name: str) -> None:
    _show_board(page)
    row = page.locator('[data-onboarding="task-row"]', has_text=name).first
    row.click()
    page.wait_for_selector(
        f'{PANEL_DIALOG} [data-testid="conversation-view"]',
        timeout=10_000,
    )


def _close_task_panel(page: Page) -> None:
    overlay = page.locator(PANEL_OVERLAY)
    if overlay.count():
        overlay.first.click()
    page.wait_for_selector(PANEL_OVERLAY, state="detached", timeout=10_000)
    _show_board(page)


def _create_task(
    api_url: str,
    user_query: str,
    root_id: str,
    *,
    name: str,
    input_text: str,
) -> dict:
    query = urllib.parse.urlencode({"user": user_query})
    body = {
        "root_id": root_id,
        "input": input_text,
        "name": name,
        "create_worktree": False,
    }
    task = (
        _post_json(
            f"{api_url}/api/tasks?{query}",
            body,
        ).get("task")
        or {}
    )
    if not task.get("id"):
        raise AssertionError(f"task create failed: {task}")
    return {"id": task["id"], "root_id": root_id, "name": name}


@pytest.fixture(scope="module")
def conversation_task(api_url: str, user_query: str, project: dict) -> dict:
    root_id = str(project["id"])
    return _create_task(
        api_url,
        user_query,
        root_id,
        name="对话式任务 E2E",
        input_text="请实现用户登录功能",
    )


@pytest.fixture(scope="module")
def legacy_task(api_url: str, user_query: str, project: dict, config_dir: Path) -> dict:
    root_id = str(project["id"])
    task = _create_task(
        api_url,
        user_query,
        root_id,
        name="历史任务 E2E",
        input_text="",
    )
    _seed_legacy_stages(config_dir, root_id, task["id"], DEFAULT_STAGES)
    return {"id": task["id"], "root_id": root_id, "name": "历史任务 E2E"}


# ── 用例 ───────────────────────────────────────────────────────────────────


def test_conversation_task_full_flow(authed_page: Page, conversation_task: dict) -> None:
    """输入框契约：选择切换、发送键启用态、留言进面、旧 testid 退役。"""
    page = authed_page
    _open_task(page, conversation_task["name"])

    # 1. 对话式视图打开；输入框渲染在面板里。
    page.wait_for_selector('[data-testid="conversation-view"]', timeout=10_000)
    composer = page.locator(COMPOSER)
    assert composer.count() == 1
    assert page.locator('[data-testid="legacy-summary-reply"]').count() == 0

    # 2. 选择「禁用 workflow」：触发器在输入框内，选项菜单 portal 到 body。
    trigger = page.locator(f'{COMPOSER} [data-testid="workflow-selector-trigger"]').first
    trigger.click()
    page.locator('[data-testid="workflow-choice-disabled"]').first.click()
    assert trigger.get_attribute("data-choice") == "disabled"

    editor = page.locator(f"{COMPOSER} .token-editor-input").first
    send = page.locator(SEND).first

    # 3. 空内容 → 发送禁用；输入后启用。
    assert send.is_disabled()
    message = "请只回复「收到」，确认对话可用。不要修改任何文件。"
    editor.click()
    page.keyboard.type(message)
    assert not send.is_disabled()

    # 4. 发送：留言进队列或被消费进转录。隔离实例没有可用 agent，Router 回合
    #    可能消费留言后即失败，两个面都算有效的进面证据。
    send.click()
    queued = page.locator('[data-testid="queued-message"]')
    transcript_user = page.locator('[data-testid="transcript-message-user"]')
    deadline = time.time() + 30
    while time.time() < deadline:
        if queued.count() or transcript_user.count():
            break
        page.wait_for_timeout(500)
    assert queued.count() or transcript_user.count(), (
        f"留言没有进面：queued={queued.count()}, transcript_user={transcript_user.count()}"
    )

    # 5. 发送成功后输入框清空，发送键回到禁用。
    deadline = time.time() + 10
    while time.time() < deadline and not send.is_disabled():
        page.wait_for_timeout(250)
    assert send.is_disabled(), "发送后发送键应回到禁用"

    # 6. 旧活动流 testid 全部退役。
    for testid in ("activity-input", "activity-send", "activity-user",
                   "activity-agent", "activity-footer", "activity-status"):
        assert page.locator(f'[data-testid="{testid}"]').count() == 0, \
            f"旧 testid {testid} 应已退役"

    _close_task_panel(page)


def test_legacy_task_no_stages_card(authed_page: Page, legacy_task: dict) -> None:
    """历史阶段任务不再渲染阶段卡（G-WTQ 契约迁移）。

    旧版此用例断言遗留总结卡（legacy-summary-reply）+ 阶段列表
    （legacy-stages-collapsible / legacy-stage-row）照常渲染。这套 UI 已从
    web/src 整体移除（无 hasLegacyStages 分支、无 legacy-* testid）；最终契约
    是：任何任务的详情面板一律渲染对话流，阶段卡不再出现。
    """
    page = authed_page
    _open_task(page, legacy_task["name"])

    assert page.locator('[data-testid="conversation-view"]').count() >= 1
    for testid in ("legacy-summary-reply", "legacy-stages-collapsible",
                   "legacy-stage-row"):
        assert page.locator(f'[data-testid="{testid}"]').count() == 0, \
            f"阶段卡 {testid} 应已退役"

    _close_task_panel(page)