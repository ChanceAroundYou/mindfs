"""任务对话里的提问待答 / HumanGate 审批卡：隔离实例浏览器验收。

与 `e2e/test_conversation_task.py` 的区别：那个文件由 conftest 自己起一个随机端口
的后端（没有 `-agent-config`，跑不了真实 Agent）。这个文件打的是
`scripts/mindfs-iso.sh start` 起的实例（默认 `http://127.0.0.1:7431/mindfs`），
它指向工作区源码与 `web/dist`，并带 `agents.json`，所以能跑真实 Claude 回合。

跑法：

    bash scripts/mindfs-iso.sh start
    .venv/bin/python -m pytest e2e/test_task_prompt_cards_iso.py -v -p no:cacheprovider

真实 Agent 用例会继承隔离实例的 Claude 默认模型。若那个模型在当前代理上限流，
表现为 runflow 节点行 status=fail（输出里带 429 正文），用例会立即失败并打出该
错误正文；换一个可用模型后再跑（隔离实例的 preferences `agents.claude.model`）。

覆盖（G-WTQ 最终契约）：

- HumanGate 停住：节点停成 pending+awaiting_approval；审批真值 = 任务投影里的
  source=workflow_gate 待答（ensureWorkflowGatePendingAsk 已接线，旧 known-gap
  「Web 侧没有创建者、批准只在飞书」已退役）。Web 侧在任务对话时间线中渲染统一审批卡
  `task-pending-ask[data-source="workflow_gate"]`，选批准并提交 走统一 answer 端点
  真实放行 gate；composer 不再被审批阻塞（提问/审批统一由 TaskPendingAskCard
  处理，普通留言照发——但留言不代替审批）；任务停 pending；旧审批端点
  POST /api/tasks/{id}/human-gate 已随统一 PendingAsk 端点下线（404）。
- 真实 Agent 提问（新契约）：直连回合（workflow disabled）经内置单节点 Workflow
  走 NodeRunner 进入任务主会话；Claude 调 AskUserQuestion 的真值是会话进入
  awaiting_answer（GET /api/sessions 的标志位），**不投影进任务待答** —— 计划
  §10.2：Node 普通问题不自动进入用户待办，用户在 Node Session 内介入。本用例钉：
  回合真的执行（runflow 节点行存在）、会话进入 awaiting_answer、任务投影无
  question 待答、composer 保持可用、cancel 后收口。

known-gaps：
- 任务卡的提问面（task-pending-ask[data-kind="question"]）只服务 Router 派发的
  ask_user 待答，其 REST 往返由 test_task_router_r0.py S3 钉住。Node Session 内的
  AskUserQuestion 没有 REST 可发现的 ask id（投影刻意排除 node 来源），作答走 WS
  会话通道 —— 本文件不钉「卡内作答 → Agent 回复所选标签」的 UI 往返，只钉上面
  的可观察真值。
- 审批停住时发普通留言不代替审批（旧 D4「composer 被阻塞」语义迁移）由服务端
  侧用例钉住（test_task_router_coordinate_c.py）；本文件只在 UI 面复钉「留言照发、
  gate 不动」。

旧契约残留（已退役，本文件不再依赖）：
- `/api/tasks/{id}/activities` 活动流与 `task_activities` 表整体退役；
- task-question-card / conversation-prompt-pending / activity-input /
  activity-send / task-human-gate* testid 全部作废；
- 「提问活动行 blocking composer」不再成立：composer 始终可用。

数据准备全部走隔离实例的 HTTP API（`?user=<隔离账户 id>`），不碰线上 7331。
"""

from __future__ import annotations

import json
import os
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, Callable

import pytest
from playwright.sync_api import Page, sync_playwright


ISO_URL = os.environ.get("MINDFS_ISO_URL", "http://127.0.0.1:7431/mindfs").rstrip("/")
ISO_ACCOUNT = Path(os.environ.get("MINDFS_ISO_ACCOUNT", "/tmp/mindfs-iso/account"))
ISO_PROJECT = Path(os.environ.get("MINDFS_ISO_PROJECT", "/tmp/mindfs-iso/proj"))
# 真实 Agent 的回合包含冷启动与模型思考；给足时间，但不要无限等。
AGENT_TIMEOUT = float(os.environ.get("MINDFS_ISO_AGENT_TIMEOUT", "240"))

VIEW_SWITCHER = '[data-onboarding="main-view-switcher"]'
WORKSPACE = '[data-onboarding="workspace"]'
PANEL_DIALOG = ".mindfs-panel-dialog"
PANEL_OVERLAY = ".mindfs-panel-overlay"
TASK_REFRESH = '[data-onboarding="task-refresh"]'

CONVERSATION = '[data-testid="conversation-view"]'
MESSAGE_INPUT = '[data-testid="task-message-input"]'
MESSAGE_SEND = '[data-testid="task-message-send"]'
# G-WTQ 后提问/审批统一由任务对话时间线中的 TaskPendingAskCard 渲染：
# task-question-card / conversation-prompt-pending / activity-input /
# activity-send / task-human-gate* 都已退役。
PENDING_ASK_CARD = '[data-testid="task-pending-ask"]'
PENDING_ASK_APPROVE = '[data-testid="task-pending-ask-approve"]'
WORKFLOW_TRIGGER = '[data-testid="workflow-selector-trigger"]'
WORKFLOW_CHOICE_DISABLED = '[data-testid="workflow-choice-disabled"]'


# ── HTTP ────────────────────────────────────────────────────────────────────


def _request(method: str, path: str, body: dict[str, Any] | None = None) -> Any:
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(
        f"{ISO_URL}{path}",
        data=data,
        headers={"Content-Type": "application/json"},
        method=method,
    )
    with urllib.request.urlopen(req, timeout=60) as resp:
        raw = resp.read().decode()
    return json.loads(raw) if raw else {}


def _post_raw(iso: dict[str, str], path: str, payload: dict[str, Any]) -> int:
    """POST 并原样返回状态码（4xx/5xx 不抛异常）：用于钉退役端点的 404。"""
    req = urllib.request.Request(
        _api(path, iso["user_query"]),
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status
    except urllib.error.HTTPError as err:
        return err.code


def _api(path: str, user_query: str) -> str:
    """把 `user=<隔离账户>` 拼到路径上（路径已有 query 时用 `&`）。"""
    return path + ("&" if "?" in path else "?") + user_query


def _poll(fn: Callable[[], Any], timeout: float, what: str, interval: float = 0.5) -> Any:
    deadline = time.time() + timeout
    last: Any = None
    while time.time() < deadline:
        last = fn()
        if last:
            return last
        time.sleep(interval)
    raise AssertionError(f"等待 {what} 超时（{timeout:.0f}s），最后一次结果：{last!r}")


# ── fixtures ────────────────────────────────────────────────────────────────


@pytest.fixture(scope="session")
def iso() -> dict[str, str]:
    """隔离实例的地址、账户与项目；实例没起就直接失败，而不是静默跳过。"""
    try:
        _request("GET", "/health")
    except Exception as exc:  # noqa: BLE001 - 没起实例是一种明确的前置失败
        pytest.fail(
            f"隔离实例不可达：{ISO_URL}（{exc}）。先跑 `bash scripts/mindfs-iso.sh start`。"
        )
    if not ISO_ACCOUNT.is_file():
        pytest.fail(f"找不到隔离账户文件：{ISO_ACCOUNT}（先跑 mindfs-iso.sh start）")
    lines = ISO_ACCOUNT.read_text(encoding="utf-8").splitlines()
    if len(lines) < 3:
        pytest.fail(f"隔离账户文件格式不完整：{ISO_ACCOUNT}")
    user, password, uid = (line.strip() for line in lines[:3])
    user_query = f"user={urllib.parse.quote(uid)}"
    dirs = _request("GET", _api("/api/dirs", user_query))
    project = next(
        (
            d
            for d in dirs
            if str(d.get("root_path") or d.get("path") or "").rstrip("/") == str(ISO_PROJECT)
        ),
        None,
    )
    if not project or not project.get("id"):
        pytest.fail(f"隔离项目未注册：{ISO_PROJECT}（dirs={dirs}）")
    return {
        "user": user,
        "password": password,
        "uid": uid,
        "user_query": user_query,
        "root": str(project["id"]),
    }


@pytest.fixture(scope="session")
def page(iso: dict[str, str]):
    """登录隔离实例的浏览器页；登录走真实表单，与用户看到的一致。"""
    with sync_playwright() as p:
        browser = p.chromium.launch()
        context = browser.new_context(viewport={"width": 1440, "height": 900})
        page = context.new_page()
        _login(page, iso)
        try:
            yield page
        finally:
            browser.close()


# ── 浏览器导航 ──────────────────────────────────────────────────────────────


def _login(page: Page, iso: dict[str, str]) -> None:
    page.goto(f"{ISO_URL}/", wait_until="domcontentloaded")
    page.wait_for_selector('input[autocomplete="username"]', timeout=60_000)
    page.fill('input[autocomplete="username"]', iso["user"])
    page.fill('input[autocomplete="current-password"]', iso["password"])
    page.press('input[autocomplete="current-password"]', "Enter")
    page.wait_for_selector(WORKSPACE, timeout=60_000)
    try:
        page.click('button:has-text("Skip tour")', timeout=4_000)
        page.wait_for_selector('button:has-text("Skip tour")', state="detached", timeout=5_000)
    except Exception:  # noqa: BLE001 - 引导浮层只在首次登录出现
        pass


def _close_panel(page: Page) -> None:
    overlay = page.locator(PANEL_OVERLAY)
    if overlay.count() == 0:
        return
    page.mouse.click(4, 4)
    overlay.first.wait_for(state="detached", timeout=5_000)


def _open_task(page: Page, name: str) -> None:
    _close_panel(page)
    page.locator(VIEW_SWITCHER).first.get_by_role("tab", name="Board", exact=True).click()
    page.wait_for_selector(WORKSPACE, timeout=20_000)
    page.click(TASK_REFRESH)
    card = page.get_by_text(name, exact=True).first
    card.wait_for(state="visible", timeout=20_000)
    card.click()
    page.wait_for_selector(PANEL_DIALOG, timeout=10_000)
    page.wait_for_selector(CONVERSATION, timeout=20_000)


# ── 数据准备 ────────────────────────────────────────────────────────────────


def _publish_gate_workflow(iso: dict[str, str], suffix: str) -> str:
    # G-WTQ 图校验（ValidateWorkflowDefinitionForAuthoring）：末端 human_gate 直接拒绝
    # ——「批了也不会发生任何事」。审批只能拦在执行中间，所以图必须是 gate → notify；
    # 批准前 notify 不跑，批准后 notify 随后续跑完。
    workflow_id = f"e2e-gate-{suffix}"
    _request(
        "POST",
        _api("/api/workflows", iso["user_query"]),
        {
            "workflow_id": workflow_id,
            "author": "e2e",
            "graph": {
                "nodes": [
                    {
                        "id": "gate",
                        "name": "gate",
                        "kind": "human_gate",
                        "params": {"prompt": f"确认可以继续吗？({suffix})"},
                    },
                    {
                        "id": "notify",
                        "name": "notify",
                        "kind": "notify",
                        "params": {"message": "已批准，继续。"},
                    },
                ],
                "edges": [{"from": "gate", "to": "notify"}],
            },
        },
    )
    published = _request(
        "POST",
        _api(f"/api/workflows/{workflow_id}/publish", iso["user_query"]),
        {"confirmed_revision": "r1", "published_by": "e2e"},
    )
    version = ((published.get("version") or {}).get("version") or "").strip()
    assert version, f"发布 gate 工作流失败：{published}"
    return version


def _create_task(iso: dict[str, str], name: str) -> dict[str, Any]:
    detail = _request(
        "POST",
        _api("/api/tasks", iso["user_query"]),
        {"root_id": iso["root"], "input": "", "name": name},
    )
    task = detail.get("task") or {}
    assert task.get("id"), f"创建任务失败：{detail}"
    return task


def _start_gate_run(iso: dict[str, str], task_id: str, version: str) -> None:
    """留言队列触发回合（旧 /activities 活动入口随 Activity 退役删除）。"""
    _request(
        "POST",
        _api(f"/api/tasks/{task_id}/messages", iso["user_query"]),
        {
            "root_id": iso["root"],
            "body": "开始人工确认",
            "workflow_choice": "specified",
            "workflow_version_id": version,
        },
    )


# ── 契约观察助手 ────────────────────────────────────────────────────────────


def _task_item(iso: dict[str, str], task_id: str) -> dict[str, Any]:
    """任务列表里的本任务条目（含 pending_asks 等附加字段）。"""
    payload = _request(
        "GET", _api(f"/api/tasks?root={iso['root']}", iso["user_query"])
    )
    for item in payload.get("items") or []:
        task = item.get("task") or {}
        if task.get("id") == task_id:
            return task
    return {}


def _task_status(iso: dict[str, str], task_id: str) -> str:
    return str(_task_item(iso, task_id).get("status") or "")


def _messages(iso: dict[str, str], task_id: str) -> list[dict[str, Any]]:
    """未消费留言（message_queue 真值；消费后从队列删除）。"""
    payload = _request(
        "GET",
        _api(f"/api/tasks/{task_id}/messages?root_id={iso['root']}", iso["user_query"]),
    )
    return payload.get("messages") or []


def _gate_asks(iso: dict[str, str], task_id: str) -> list[dict[str, Any]]:
    asks = _task_item(iso, task_id).get("pending_asks") or []
    return [ask for ask in asks if ask.get("source") == "workflow_gate"]


def _wait_gate_ask(iso: dict[str, str], task_id: str, timeout: float = 60.0) -> dict[str, Any]:
    return _poll(
        lambda: (_gate_asks(iso, task_id) or [None])[0],
        timeout,
        "workflow_gate 审批待答（任务投影）",
        interval=1.0,
    )


def _gate_node(iso: dict[str, str], task_id: str) -> dict[str, Any]:
    """gate 节点的行（按 graph_node_id 匹配）；停住 = status=pending +
    pending_reason=awaiting_approval，没有独立的 gate 卡实体。"""
    payload = _request(
        "GET",
        _api(f"/api/tasks/{task_id}/runflow/nodes?root_id={iso['root']}", iso["user_query"]),
    )
    for node in payload.get("runflow_nodes") or []:
        if node.get("graph_node_id") == "gate":
            return node
    return {}


def _wait_gate_node(iso: dict[str, str], task_id: str) -> dict[str, Any]:
    """等 gate 节点行出现并停住：pending + awaiting_approval。"""

    def fetch():
        node = _gate_node(iso, task_id)
        if (
            node.get("status") == "pending"
            and node.get("pending_reason") == "awaiting_approval"
        ):
            return node
        return None

    return _poll(fetch, 30, "gate 节点停成 pending+awaiting_approval")


def _sessions(iso: dict[str, str]) -> list[dict[str, Any]]:
    payload = _request("GET", _api(f"/api/sessions?root={iso['root']}", iso["user_query"]))
    return payload.get("items") or []


def _awaiting_sessions(iso: dict[str, str], exclude: set[str] | None = None) -> list[dict[str, Any]]:
    """会话里有待答工具调用（AskUserQuestion 等）→ awaiting_answer 标志。"""
    exclude = exclude or set()
    return [
        s
        for s in _sessions(iso)
        if s.get("awaiting_answer") and s.get("sessionKey") not in exclude
    ]


def _runflow_nodes(iso: dict[str, str], task_id: str) -> list[dict[str, Any]]:
    payload = _request(
        "GET",
        _api(f"/api/tasks/{task_id}/runflow/nodes?root_id={iso['root']}", iso["user_query"]),
    )
    return payload.get("runflow_nodes") or []


# ── 用例 ────────────────────────────────────────────────────────────────────


def test_human_gate_parks_node_and_web_approval_card(
    page: Page, iso: dict[str, str]
) -> None:
    """Gate 停住契约（G-WTQ 终态）：节点 pending+awaiting_approval、审批真值是任务
    投影里的 workflow_gate 待答；Web 侧统一审批卡渲染在任务对话时间线中，选批准并提交
    走统一 answer 端点真实放行 gate。composer 不再被审批阻塞——普通留言照发，
    但不代替审批；任务停 pending；旧审批端点 404 且不改状态。
    """
    suffix = str(int(time.time()))
    name = f"HumanGate 停住 E2E {suffix}"
    version = _publish_gate_workflow(iso, suffix)
    task = _create_task(iso, name)
    _start_gate_run(iso, task["id"], version)
    ask = _wait_gate_ask(iso, task["id"])
    _wait_gate_node(iso, task["id"])

    assert ask.get("kind") == "approval", f"审批待答形态不对：{ask}"
    # 任务级 paused 已退役：停住时任务停 pending（词表 pending/running/success/cancelled）。
    # 投影可能短暂给 running（防闪守卫），轮询到 pending 为止。
    assert _poll(lambda: _task_status(iso, task["id"]) == "pending", 20, "task pending")

    _open_task(page, name)

    # 审批卡渲染在任务对话时间线中（TaskPendingAskCard）：source=workflow_gate，
    # 摘要带 gate prompt。
    card = page.locator(f'{PENDING_ASK_CARD}[data-source="workflow_gate"]').first
    card.wait_for(state="visible", timeout=20_000)
    assert f"({suffix})" in card.inner_text(), f"审批卡没带 gate prompt：{card.inner_text()}"

    # composer 不再被审批阻塞：输入框可用，普通留言照发。留言不代替审批
    # （旧 D4 语义迁移）：发一条消息进队列，gate 仍停住、待答仍在。
    page.wait_for_selector(MESSAGE_INPUT, timeout=10_000)
    page.fill(f"{MESSAGE_INPUT} [contenteditable='true']", f"再想想，先别批（{suffix}）。")
    page.click(MESSAGE_SEND)
    _poll(
        lambda: any("再想想" in str(m.get("body") or "") for m in _messages(iso, task["id"])),
        30,
        "普通留言进队列",
        interval=1.0,
    )
    assert _gate_asks(iso, task["id"]), "普通留言不应消费 workflow_gate 待答"
    node_mid = _gate_node(iso, task["id"])
    assert (node_mid.get("status"), node_mid.get("pending_reason")) == (
        "pending",
        "awaiting_approval",
    ), f"普通留言不应放行 gate：{node_mid}"

    # 旧审批端点已随统一 PendingAsk 端点下线：404，且节点保持停住。
    assert (
        _post_raw(iso, f"/api/tasks/{task['id']}/human-gate", {"decision": "approve"})
        == 404
    )
    after = _gate_node(iso, task["id"])
    assert (after.get("status"), after.get("pending_reason")) == (
        "pending",
        "awaiting_approval",
    ), f"404 不应改变节点状态：{after}"
    assert _task_status(iso, task["id"]) in ("pending", "running"), (
        "任务不应被 404 取消"
    )

    # Web 侧可以真实驱动审批（统一审批卡 + 统一 answer 端点）：选批准并提交 →
    # 待答收口、gate 节点放行（notify 随后续跑，gate 不再 awaiting_approval）。
    submit = card.locator('[data-testid="ask-user-submit"]')
    assert submit.is_disabled()
    card.locator(PENDING_ASK_APPROVE).first.check()
    assert submit.is_enabled(), "选中批准后应可提交"
    submit.click()
    _poll(lambda: not _gate_asks(iso, task["id"]), 60, "approve 后 workflow_gate 待答收口", interval=1.0)

    def gate_released():
        node = _gate_node(iso, task["id"])
        if node.get("status") != "pending" or node.get("pending_reason") != "awaiting_approval":
            return node
        return None

    released = _poll(gate_released, 120, "gate 节点放行", interval=1.0)
    assert released.get("status") in ("pending", "running", "success"), (
        f"放行后 gate 节点不应失败：{released}"
    )
    assert _task_status(iso, task["id"]) not in ("failed", "cancelled"), "审批链路不应把任务弄失败"

    _close_panel(page)


def test_human_gate_legacy_endpoint_retired_without_side_effects(
    iso: dict[str, str]
) -> None:
    """旧审批端点退役契约：POST /api/tasks/{id}/human-gate 已随统一 PendingAsk 下线（404），
    404 不产生副作用：节点仍停住、审批待答仍在、任务不被取消。

    旧用例「驳回 → 卡片收口 cancelled → 任务 cancelled」依赖的 GATE_REJECT 按钮与
    task-human-gate* 卡 testid 已退役；Web 侧的审批驱动（统一审批卡 + 统一 answer
    端点）由上一用例钉住，这条纯 API 即可，不需要浏览器。
    """
    suffix = str(int(time.time())) + "r"
    name = f"HumanGate 驳回退役 E2E {suffix}"
    version = _publish_gate_workflow(iso, suffix)
    task = _create_task(iso, name)
    _start_gate_run(iso, task["id"], version)
    _wait_gate_ask(iso, task["id"])
    _wait_gate_node(iso, task["id"])

    # 旧端点 404（路由已删；统一 answer 端点接管）。
    assert (
        _post_raw(iso, f"/api/tasks/{task['id']}/human-gate", {"decision": "reject"})
        == 404
    )

    # 404 不产生副作用：节点仍停住、审批待答仍在，任务没有被取消。
    after = _gate_node(iso, task["id"])
    assert (after.get("status"), after.get("pending_reason")) == (
        "pending",
        "awaiting_approval",
    ), f"404 不应改变节点状态：{after}"
    assert _gate_asks(iso, task["id"]), "404 不应消费审批待答"
    assert _task_status(iso, task["id"]) in ("pending", "running"), (
        "任务不应被 404 取消"
    )


def test_real_agent_question_surfaces_in_session_not_task_card(
    page: Page, iso: dict[str, str]
) -> None:
    """真实 Agent 提问（G-WTQ 终态契约）：直连回合（workflow disabled）经内置
    单节点 Workflow 走 NodeRunner 进入任务主会话；Claude 调 AskUserQuestion 的
    真值是会话进入 awaiting_answer（GET /api/sessions），且不投影进任务待答
    （计划 §10.2：Node 普通问题不自动进入用户待办，用户在 Node Session 内介入）。

    同时钉：composer 等待期间保持可用（旧「输入被挡」语义已退役），cancel 后
    收口。旧用例的「任务提问卡出卡 → 卡内作答 → Agent 回复所选标签」UI 往返
    随活动流退役；任务卡提问面只服务 Router ask_user 待答，其 REST 往返由
    test_task_router_r0.py S3 钉住（见文件头 known-gaps）。
    """
    suffix = str(int(time.time())) + "q"
    name = f"Agent 提问 E2E {suffix}"
    task = _create_task(iso, name)

    # 记下发起前已在等待的会话，避免把别的会话的 awaiting_answer 当成本例的证据。
    pre_existing = {s.get("sessionKey") for s in _awaiting_sessions(iso)}

    _open_task(page, name)
    # 直连回合：workflow 选择器常驻可见（高级开关已退役）：点触发器开菜单，
    # 选「不启用工作流」。菜单 portal 到 body，不在输入框里，选项用不带前缀的
    # 定位。留言队列为真值（旧 activity-send 已退役）。
    page.locator(f"{MESSAGE_INPUT} {WORKFLOW_TRIGGER}").click()
    page.wait_for_selector('[data-testid="workflow-menu"]', timeout=10_000)
    page.locator(WORKFLOW_CHOICE_DISABLED).click()
    page.fill(f"{MESSAGE_INPUT} [contenteditable='true']", (
        "Use the AskUserQuestion tool exactly once to ask me which color I prefer, "
        "with two options: 'crimson' and 'azure'. After I answer, reply with exactly "
        "the chosen label and nothing else. Do not use any other tool."
    ))
    page.click(MESSAGE_SEND)

    # 回合真的执行：内置单节点 Workflow 留下 runflow 节点行（NodeRunner）。
    # 节点失败（限流/鉴权/崩溃，如 429 重试耗尽）立刻带证据失败，而不是等满
    # timeout 把真正原因藏起来。
    deadline = time.time() + AGENT_TIMEOUT
    awaiting = None
    while time.time() < deadline:
        nodes = _runflow_nodes(iso, task["id"])
        for node in nodes:
            if node.get("status") == "fail":
                raise AssertionError(
                    "真实 Agent 回合失败，不会再有提问："
                    + json.dumps(node.get("output") or {}, ensure_ascii=False)[:400]
                )
        awaiting = next(iter(_awaiting_sessions(iso, exclude=pre_existing)), None)
        if awaiting:
            break
        time.sleep(1.0)
    assert awaiting, f"等待真实 Agent 发起 AskUserQuestion 超时（{AGENT_TIMEOUT:.0f}s）"

    # Node 提问不进用户待办：任务投影里没有 question 待答（计划 §10.2）。
    asks = _task_item(iso, task["id"]).get("pending_asks") or []
    assert not any(a.get("kind") == "question" for a in asks), (
        f"Node 提问不应投影进任务待答：{asks}"
    )

    # composer 不被等待阻塞：输入框保持可用（提问/审批不占对话流）。
    assert page.locator(MESSAGE_INPUT).count() >= 1, "等待作答期间 composer 应保持可用"

    # cancel 收口：任务取消后，会话不再 awaiting answer。
    _request(
        "POST",
        _api(f"/api/tasks/{task['id']}/cancel", iso["user_query"]),
        {"root_id": iso["root"]},
    )
    _poll(
        lambda: not _awaiting_sessions(iso, exclude=pre_existing),
        90,
        "cancel 后会话收口（不再 awaiting answer）",
        interval=2.0,
    )
    assert _task_status(iso, task["id"]) == "cancelled", "cancel 后任务应为 cancelled"

    _close_panel(page)

def test_task_pending_ask_mobile_submit_and_retry():
    """离线挂载任务卡，模拟失败和成功回执，不依赖已登录账户或模型。"""
    web = Path(__file__).resolve().parents[1] / "web"
    script = subprocess.check_output(
        ["node_modules/.bin/esbuild", "--loader=tsx", "--bundle", "--jsx=automatic", "--define:import.meta.env={}"],
        cwd=web, text=True, input="""
        import {createRoot} from 'react-dom/client';
        import {I18nProvider} from './src/i18n/index';
        import {TaskPendingAskCard} from './src/components/task/TaskPendingAskCard';
        import {bootstrapService} from './src/services/net/bootstrap';
        bootstrapService.canUseProtectedAPI = () => true;
        window.calls = [];
        window.fetch = async (_, init) => {
          window.calls.push(JSON.parse(init.body));
          return window.calls.length === 1
            ? new Response(JSON.stringify({error:'retry'}), {status:400})
            : new Response('{}');
        };
        const task = {id:'task', root_id:'root', pending_asks:[
          {id:'ask', kind:'question', source:'router',
           questions:[{id:'choice',question:'Which?',options:[{label:'A'}]}]},
          {id:'gate', source:'action_gate', kind:'approval', action_summary:'finish_worktree'},
        ]};
        createRoot(document.body).render(<I18nProvider>
          <TaskPendingAskCard task={task} rootId='root'/>
        </I18nProvider>);
        """,
    )
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=os.getenv("CHROMIUM_EXECUTABLE"))
        page = browser.new_page(viewport={"width": 390, "height": 820})
        page.set_default_timeout(3000)
        page.set_content("<body></body>")
        page.add_script_tag(content=script)
        question = page.locator(PENDING_ASK_CARD).first
        radio = question.get_by_role("radio")
        radio.check()
        submit = question.get_by_test_id("ask-user-submit")
        assert submit.is_enabled()
        submit.click()
        question.get_by_test_id("ask-user-submit-error").wait_for()
        assert radio.is_checked() and submit.is_enabled()
        submit.click()
        page.wait_for_function("calls.length === 2")
        assert page.evaluate("calls[1].answers") == {"choice": "A"}
        gate = page.locator(PENDING_ASK_CARD).last
        gate.locator("textarea").fill("note")
        assert gate.get_by_test_id("ask-user-submit").is_disabled()
        gate.get_by_test_id("task-pending-ask-reject").check()
        gate.get_by_test_id("ask-user-submit").click()
        page.wait_for_function("calls.length === 3")
        assert page.evaluate("calls[2].action") == "reject"
        assert page.evaluate("calls[2].note") == "note"
        browser.close()
