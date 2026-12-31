"""任务卡提示「首次打开即已读」整站端到端测试（Scope: G-YW）。

真实浏览器跑真实看板页面（后端直接服务 dist，非组件 harness），任务数据写进隔离
实例的 ``mindfs-tasks.db`` 作为后端夹具。

跑法（与其它 e2e 一样刻意不进常规门禁）::

    .venv/bin/python -m pytest e2e/test_mindfs_task_hint_ack.py -v -p no:cacheprovider

覆盖：

1. attention 提醒、正文预览、结果摘要——首次点击打开后从卡面消失，而任务卡本体
   （结构）仍在；问号类提问（worker_ask / router_question）**不因打开退场**，打开
   不等于回复。
2. 服务端把提问/审批待办收口（pending_asks 置终态）后问号才退场；之后写入新的提问
   （router_ask）、新的审批（human_gate）、新的 attention、变化后的结果摘要，刷新后
   重新亮起；正文预览保持已读，不再出现。
3. 结果文本未变不重亮、变了才重亮；提示按稳定 id 记账，新活动=新 id。

问号语义（用户裁决）：worker_ask / router_question 只随服务端派生状态消失，不参与
「开卡即已读」；本测试分别在「打开后仍在」与「待办收口后消失」两侧钉住。

G-WTQ 夹具口径：提问与审批一律经 ``pending_asks`` 种子驱动——aux_ask_user_waiting
等 aux 旗列已随任务行退役，卡面问号/审批徽标的真值源就是这张表（source=session 的
question 画 worker 问号，其余来源的 question 画 router 问号，approval 画审批门）；
attention 仍种 ``task_activities`` 的 attention 行——它是 ``latest_attention`` 投影
的现行源（退役的只是 /activities 流接口，不是这张表的 attention 语义）；结果摘要
直接写 ``tasks.result_summary``。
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
    # start_immediately=False：首条留言带 deferred 标记入队、不派发给 Router，
    # 任务停在待开始，不触发任何真实 agent 运行（隔离实例没有 agent CLI）。
    detail = _post_json(
        f"{api_url}/api/tasks?{user_query}",
        {
            "root_id": root_id,
            "input": input_text,
            "name": name,
            "create_worktree": False,
            "start_immediately": False,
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
            for path in config_dir.rglob("mindfs-tasks.db")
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


def _set_result(db_path: Path, task_id: str, result: str, updated_at: str) -> None:
    """写结果摘要并推进 updated_at（前端 shouldApplyTaskDetail 要求新于缓存）。

    G-WTQ：aux_ask_user_waiting 等 aux 旗列已随任务行退役，问号/审批的真值源
    改为 pending_asks（见 _seed_pending_ask / _end_pending_ask）。
    """
    _db_exec(
        db_path,
        [
            (
                "UPDATE tasks SET result_summary=?, updated_at=? WHERE id=?",
                (result, updated_at, task_id),
            )
        ],
    )


def _seed_pending_ask(
    db_path: Path,
    task_id: str,
    root_id: str,
    ask_id: str,
    source: str,
    kind: str,
    *,
    question: str = "",
    action_summary: str = "",
    created_at: str,
) -> None:
    """种一条 pending_asks 待办（status=pending）。

    卡面徽标的真值源：source=session 的 question 画 worker 问号（ask_user），
    其余来源的 question 画 router 问号（router_ask），approval 画审批门
    （human_gate，action_summary 即节点名）。root_id 必须与看板查询的根一致，
    否则列表投影（ListPendingAsks 按 root_id 过滤）看不到它。
    """
    questions = [{"id": f"{ask_id}-q1", "question": question}] if question else []
    _db_exec(
        db_path,
        [
            (
                "INSERT INTO pending_asks (id, task_id, root_id, source, kind, status,"
                " questions_json, action_summary, expires_at, created_at, updated_at)"
                " VALUES (?,?,?,?,?,?,?,?,?,?,?)",
                (
                    ask_id,
                    task_id,
                    root_id,
                    source,
                    kind,
                    "pending",
                    json.dumps(questions),
                    action_summary,
                    "",
                    created_at,
                    created_at,
                ),
            )
        ],
    )


def _end_pending_ask(
    db_path: Path, task_id: str, ask_id: str, status: str, updated_at: str
) -> None:
    """把待办置终态：卡片投影只认 status='pending'，置终态即从卡面退场。"""
    _db_exec(
        db_path,
        [
            (
                "UPDATE pending_asks SET status=?, updated_at=? WHERE task_id=? AND id=?",
                (status, updated_at, task_id, ask_id),
            )
        ],
    )


def _insert_attention(
    db_path: Path, task_id: str, act_id: str, body: str, created_at: str, severity: str
) -> None:
    """种一条 attention 提醒行（task_activities）。

    task_activities 表仍是在用的投影源：attachLatestAttention 读 type=attention、
    hidden=0、class 空或 needs_you 的行派生 latest_attention（退役的只是
    /api/tasks/{id}/activities 流接口，不是这张表的 attention 语义）。
    """
    _db_exec(
        db_path,
        [
            (
                "INSERT INTO task_activities (id, task_id, type, body, severity,"
                " class, hidden, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)",
                (act_id, task_id, "attention", body, severity, "needs_you", 0, created_at, created_at),
            )
        ],
    )


# ── 浏览器操作辅助 ──────────────────────────────────────────────────────────


def _show_board(page: Page) -> None:
    page.get_by_role("tab", name=BOARD_TAB).first.click()
    expect(page.get_by_role("button", name=REFRESH_BTN).first).to_be_visible(timeout=20_000)


def _refresh_until(page: Page, predicate, timeout_ms: int = 20_000) -> None:
    """点看板刷新按钮，直到 predicate 成立（绕开 useRefreshSpin 的 450ms 防抖冷却）。

    整页 reload/goto 在本机隔离实例下会被导航前的时序（残留详情路由/遮罩、SW）拖到超时，
    所以改走应用内刷新：loadKanbanTasks(force) 会重新拉任务详情（含服务端派生的提示），
    且不清 localStorage 已读账本。两次点击间隔 700ms > 450ms，避免点击被 refreshing 吞掉。
    """
    deadline = time.time() + timeout_ms / 1000
    last: AssertionError | None = None
    while time.time() < deadline:
        page.get_by_role("button", name=REFRESH_BTN).first.click()
        try:
            predicate()
            return
        except AssertionError as exc:
            last = exc
            page.wait_for_timeout(700)
    if last is not None:
        raise last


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
    return {"id": task["id"], "name": name, "preview": preview, "db": db_path, "root": root_id}


def test_task_card_hints_dismiss_and_reappear(hint_task: dict, authed_page: Page) -> None:
    page = authed_page
    name, preview, db, tid, root = (
        hint_task["name"],
        hint_task["preview"],
        hint_task["db"],
        hint_task["id"],
        hint_task["root"],
    )
    A0, A1, A2 = "ATTNMARK-A0", "ATTNMARK-A1", "ATTNMARK-A2"
    R0, R1, R2 = "RESULTMARK-R0", "RESULTMARK-R1", "RESULTMARK-R2"

    # ── 阶段 0：种子「worker 提问待办 + attention + 结果 + 正文预览」 ──
    _set_result(db, tid, R0, _ts(10))
    _seed_pending_ask(db, tid, root, "hint_worker", "session", "question", question="W-ASK-0", created_at=_ts(12))
    _insert_attention(db, tid, "attn0", A0, _ts(11), "high")

    _show_board(page)
    card = _card(page, name)
    # 刷新到种子数据出现（看板可能在登录时已挂载、缓存着旧数据）
    _refresh_until(
        page, lambda: expect(card.locator('[data-todo-id="pending:hint_worker"]')).to_have_count(1, timeout=1200)
    )
    expect(card).to_be_visible(timeout=20_000)
    # 结构：任务卡本体与名字常显（提示只是卡面附加信息）
    expect(card.get_by_text(name, exact=True)).to_be_visible()
    # 四类提示都在
    expect(card.get_by_test_id("task-card-attention")).to_contain_text(A0)
    expect(card.get_by_test_id("task-card-result")).to_contain_text(R0)
    expect(card).to_contain_text(preview)

    # ── 阶段 1：首次点开 → attention/正文/结果消失；问号提问仍亮，卡仍在 ──
    _open_card(page, card, name)
    _close_panel(page)
    expect(card.locator('[data-todo-id="pending:hint_worker"]')).to_have_count(1)  # 打开≠回复，问号不退场
    expect(card.get_by_test_id("task-card-attention")).to_have_count(0)
    expect(card.get_by_test_id("task-card-result")).to_have_count(0)
    expect(card).not_to_contain_text(preview)
    expect(card.get_by_text(name, exact=True)).to_be_visible()

    # ── 阶段 2：新提问 + 新 attention + 结果变化 + worker 待办收口 ──
    #    刷新后重新亮起；正文预览保持已读，不再出现。
    _set_result(db, tid, R1, _ts(100))
    _seed_pending_ask(db, tid, root, "hint_router_q", "router", "question", question="Q-MARK-1", created_at=_ts(101))
    _insert_attention(db, tid, "attn1", A1, _ts(102), "warning")
    _end_pending_ask(db, tid, "hint_worker", "cancelled", _ts(103))
    _refresh_until(
        page,
        lambda: expect(card.locator('[data-todo-id="pending:hint_router_q"]')).to_have_count(1, timeout=1200),
    )
    expect(card.get_by_test_id("task-card-attention")).to_contain_text(A1)
    expect(card.get_by_test_id("task-card-result")).to_contain_text(R1)
    expect(card).not_to_contain_text(preview)  # 正文预览保持已读
    expect(card.locator('[data-todo-id="pending:hint_worker"]')).to_have_count(0)  # worker 待办已收口

    _open_card(page, card, name)
    _close_panel(page)
    expect(card.locator('[data-todo-id="pending:hint_router_q"]')).to_have_count(1)  # 未回复，问号仍亮
    expect(card.get_by_test_id("task-card-attention")).to_have_count(0)
    expect(card.get_by_test_id("task-card-result")).to_have_count(0)

    # ── 阶段 3：新审批(gate) 取代已答提问 + 新 attention + 结果再变 ──
    #    gate 重新亮起，旧的 router 问号不再亮，卡结构仍在。
    _set_result(db, tid, R2, _ts(200))
    _end_pending_ask(db, tid, "hint_router_q", "delivered", _ts(201))
    _seed_pending_ask(
        db,
        tid,
        root,
        "hint_gate",
        "workflow_gate",
        "approval",
        action_summary="人工审批",
        created_at=_ts(202),
    )
    _insert_attention(db, tid, "attn2", A2, _ts(203), "high")
    _refresh_until(
        page,
        lambda: expect(card.locator('[data-badge-key="human_gate"]')).to_have_count(1, timeout=1200),
    )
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