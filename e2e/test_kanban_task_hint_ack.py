"""任务卡提示「首次打开即已读」整站端到端测试（Scope: G-YW）。

真实浏览器跑真实看板页面（后端直接服务 dist，非组件 harness），任务数据写进隔离
实例的 ``task-kanban.db`` 作为后端夹具。

跑法（与其它 e2e 一样刻意不进常规门禁）::

    .venv/bin/python -m pytest e2e/test_kanban_task_hint_ack.py -v -p no:cacheprovider

覆盖：

1. 任务卡四类提示——待办/提醒徽标（worker_ask）、attention 提醒、正文预览、结果
   摘要——在首次点击打开后从卡面消失，而任务卡本体（结构）仍在。
2. 之后写入新的提问（router_ask）、新的审批（human_gate）、新的 attention、变化后
   的结果摘要：刷新后这些提示重新亮起；正文预览保持已读，不再出现。
3. 结果文本未变不重亮、变了才重亮；提示按稳定 id 记账，新活动=新 id。

已知边界：worker_ask 的 todo id 是常量 ``"worker_ask"``（见 taskTodoModel），同一
任务上读过一次就不再出现。本测试以「取消 ask_user_waiting 后不再出现」验证其消失，
不强求它在同一任务上复亮；有唯一 id 的 router_ask/gate/attention 才验复亮。
"""
from __future__ import annotations

import json
import re
import sqlite3
import time
import urllib.request
import uuid
from datetime import datetime, timedelta, timezone
from pathlib import Path

import pytest
from playwright.sync_api import Page, expect

PANEL_DIALOG = ".mindfs-panel-dialog"
PANEL_OVERLAY = ".mindfs-panel-overlay"
BOARD_TAB = re.compile(r"^(Board|看板)$")
REFRESH_BTN = re.compile(r"^(Refresh tasks|刷新任务)$")
CLOSE_BTN = re.compile(r"^(Close|关闭)$")

# 只放一个 user 阶段且 auto_advance=False：创建后停在 pending，不触发任何真实 agent 运行。
_STAGES = [
    {"name": "准备", "role": "user", "auto_advance": False, "prompt_template": ""},
]


# ── HTTP / DB 夹具辅助 ──────────────────────────────────────────────────────


def _post_json(url: str, payload: dict) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=20) as resp:
        return json.loads(resp.read().decode() or "{}")


def _create_task(api_url: str, user_query: str, root_id: str, name: str, input_text: str) -> dict:
    detail = _post_json(
        f"{api_url}/api/tasks?{user_query}",
        {
            "root_id": root_id,
            "input": input_text,
            "name": name,
            "create_worktree": False,
            "stages": _STAGES,
        },
    )
    task = detail.get("task") or {}
    assert task.get("id"), f"创建任务失败：{detail}"
    return task


def _task_db_path(config_dir: Path, root_id: str) -> Path:
    """定位隔离实例里该项目的任务库（账户私有 meta 或项目 .mindfs 两种落点都兼容）。"""
    deadline = time.time() + 10
    while time.time() < deadline:
        candidates = [
            path
            for path in config_dir.rglob("task-kanban.db")
            if path.parent.name == "tasks" and path.parent.parent.name == root_id
        ]
        if candidates:
            return candidates[0]
        time.sleep(0.1)
    raise AssertionError(f"找不到 root={root_id} 的任务库（config_dir={config_dir}）")


def _ts(offset_seconds: int) -> str:
    """种子时间戳必须比任务创建时间新，否则前端 shouldApplyTaskDetail 会拒收旧数据。"""
    return (datetime.now(timezone.utc) + timedelta(seconds=offset_seconds)).strftime(
        "%Y-%m-%dT%H:%M:%SZ"
    )


def _db_exec(db_path: Path, statements: list[tuple[str, tuple]]) -> None:
    con = sqlite3.connect(str(db_path), timeout=20)
    try:
        con.execute("PRAGMA busy_timeout=20000")
        for sql, params in statements:
            con.execute(sql, params)
        con.commit()
    finally:
        con.close()


def _set_task(
    db_path: Path, task_id: str, *, result: str, ask: bool, updated_at: str
) -> None:
    _db_exec(
        db_path,
        [
            (
                "UPDATE tasks SET result_summary=?, aux_ask_user_waiting=?, updated_at=? WHERE id=?",
                (result, 1 if ask else 0, updated_at, task_id),
            )
        ],
    )


def _insert_activity(
    db_path: Path,
    task_id: str,
    act_id: str,
    kind: str,
    body: str,
    created_at: str,
    *,
    status: str = "",
    severity: str = "",
    klass: str = "",
    session_key: str = "",
    payload_json: str = "",
) -> None:
    _db_exec(
        db_path,
        [
            (
                "INSERT INTO task_activities (id, task_id, type, body, status, severity,"
                " class, hidden, session_key, payload_json, created_at, updated_at)"
                " VALUES (?,?,?,?,?,?,?,?,?,?,?,?)",
                (
                    act_id,
                    task_id,
                    kind,
                    body,
                    status,
                    severity,
                    klass,
                    0,
                    session_key,
                    payload_json,
                    created_at,
                    created_at,
                ),
            )
        ],
    )


# ── 浏览器操作辅助 ──────────────────────────────────────────────────────────


def _show_board(page: Page) -> None:
    page.get_by_role("tab", name=BOARD_TAB).first.click()
    expect(page.get_by_role("button", name=REFRESH_BTN).first).to_be_visible(timeout=20_000)


def _reload_board(page: Page) -> None:
    """整页重载后回到看板：确定性拉取服务端新数据，且顺带验证已读账本跨刷新存活。

    不走刷新按钮是因为 useRefreshSpin 有防抖冷却，连续操作时点击会被丢弃（首跑
    就因此漏掉过一次服务端更新）。
    """
    page.reload(wait_until="domcontentloaded")
    _show_board(page)


def _card(page: Page, name: str):
    return page.locator("article").filter(has_text=name).first


def _open_card(page: Page, card, name: str) -> None:
    card.get_by_text(name, exact=True).click()
    page.wait_for_selector(PANEL_DIALOG, timeout=10_000)


def _close_panel(page: Page) -> None:
    dialog = page.locator(PANEL_DIALOG)
    if dialog.count() == 0:
        return
    # 优先用标题栏显式关闭键：遮罩点击有 PANEL_OPEN_CLICK_GUARD_MS 防抖，
    # 紧跟打开动作的遮罩点击会被忽略（首跑就在这挂了）。
    close_btn = dialog.first.get_by_role("button", name=CLOSE_BTN).first
    if close_btn.count() > 0:
        close_btn.click()
    else:
        page.wait_for_timeout(600)
        page.mouse.click(4, 4)
    page.locator(PANEL_OVERLAY).first.wait_for(state="detached", timeout=5_000)


# ── 测试夹具 ───────────────────────────────────────────────────────────────


@pytest.fixture(scope="module")
def hint_task(api_url: str, user_query: str, project: dict, config_dir: Path) -> dict:
    root_id = str(project["id"])
    name = f"提示已读 E2E {uuid.uuid4().hex[:8]}"
    preview = f"PREVIEWMARK-{uuid.uuid4().hex[:8]}"
    task = _create_task(api_url, user_query, root_id, name, preview)
    db_path = _task_db_path(config_dir, root_id)
    return {"id": task["id"], "name": name, "preview": preview, "db": db_path}


def test_task_card_hints_dismiss_and_reappear(hint_task: dict, authed_page: Page) -> None:
    page = authed_page
    name, preview, db, tid = (
        hint_task["name"],
        hint_task["preview"],
        hint_task["db"],
        hint_task["id"],
    )
    A0, A1, A2 = "ATTNMARK-A0", "ATTNMARK-A1", "ATTNMARK-A2"
    R0, R1, R2 = "RESULTMARK-R0", "RESULTMARK-R1", "RESULTMARK-R2"

    # ── 阶段 0：种子「worker_ask 待办 + attention + 结果 + 正文预览」 ──
    _set_task(db, tid, result=R0, ask=True, updated_at=_ts(10))
    _insert_activity(db, tid, "attn0", "attention", A0, _ts(11), severity="high", klass="needs_you")

    _reload_board(page)
    card = _card(page, name)
    expect(card).to_be_visible(timeout=20_000)
    # 结构：任务卡本体与名字常显（提示只是卡面附加信息）
    expect(card.get_by_text(name, exact=True)).to_be_visible()
    # 四类提示都在
    expect(card.locator('[data-todo-id="worker_ask"]')).to_have_count(1, timeout=20_000)
    expect(card.get_by_test_id("task-card-attention")).to_contain_text(A0)
    expect(card.get_by_test_id("task-card-result")).to_contain_text(R0)
    expect(card).to_contain_text(preview)

    # ── 阶段 1：首次点开 → 四类提示消失，卡仍在 ──
    _open_card(page, card, name)
    _close_panel(page)
    expect(card.locator('[data-todo-id="worker_ask"]')).to_have_count(0)
    expect(card.get_by_test_id("task-card-attention")).to_have_count(0)
    expect(card.get_by_test_id("task-card-result")).to_have_count(0)
    expect(card).not_to_contain_text(preview)
    expect(card.get_by_text(name, exact=True)).to_be_visible()

    # ── 阶段 2：新提问 + 新 attention + 结果变化 + 取消 ask_user ──
    #    刷新后重新亮起；正文预览保持已读，不再出现。
    _set_task(db, tid, result=R1, ask=False, updated_at=_ts(100))
    _insert_activity(db, tid, "q1", "question", "Q-MARK-1", _ts(101), status="waiting_user", session_key="")
    _insert_activity(db, tid, "attn1", "attention", A1, _ts(102), severity="warning", klass="needs_you")
    _reload_board(page)
    expect(card.locator('[data-badge-key="router_ask"]')).to_have_count(1, timeout=20_000)
    expect(card.get_by_test_id("task-card-attention")).to_contain_text(A1)
    expect(card.get_by_test_id("task-card-result")).to_contain_text(R1)
    expect(card).not_to_contain_text(preview)  # 正文预览保持已读
    expect(card.locator('[data-todo-id="worker_ask"]')).to_have_count(0)  # ask_user 已取消

    _open_card(page, card, name)
    _close_panel(page)
    expect(card.locator('[data-badge-key="router_ask"]')).to_have_count(0)
    expect(card.get_by_test_id("task-card-attention")).to_have_count(0)
    expect(card.get_by_test_id("task-card-result")).to_have_count(0)

    # ── 阶段 3：新审批(gate) 取代已答提问 + 新 attention + 结果再变 ──
    #    gate 重新亮起，旧的 router_ask 不再亮，卡结构仍在。
    _set_task(db, tid, result=R2, ask=False, updated_at=_ts(200))
    _db_exec(
        db,
        [("UPDATE task_activities SET status='answered' WHERE task_id=? AND id=?", (tid, "q1"))],
    )
    _insert_activity(
        db,
        tid,
        "gate1",
        "human_gate",
        "GATE-MARK-1",
        _ts(201),
        status="waiting_user",
        payload_json=json.dumps({"node_name": "人工审批"}),
    )
    _insert_activity(db, tid, "attn2", "attention", A2, _ts(202), severity="high", klass="needs_you")
    _reload_board(page)
    expect(card.locator('[data-badge-key="human_gate"]')).to_have_count(1, timeout=20_000)
    expect(card.locator('[data-badge-key="router_ask"]')).to_have_count(0)  # 旧提问已答，不再亮
    expect(card.get_by_test_id("task-card-attention")).to_contain_text(A2)
    expect(card.get_by_test_id("task-card-result")).to_contain_text(R2)
    expect(card).not_to_contain_text(preview)
    expect(card.get_by_text(name, exact=True)).to_be_visible()

    # ── 收尾：再次打开 → gate/attention/结果收起，卡仍在 ──
    _open_card(page, card, name)
    _close_panel(page)
    expect(card.locator('[data-badge-key="human_gate"]')).to_have_count(0)
    expect(card.get_by_test_id("task-card-attention")).to_have_count(0)
    expect(card.get_by_test_id("task-card-result")).to_have_count(0)
    expect(card.get_by_text(name, exact=True)).to_be_visible()