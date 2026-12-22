#!/usr/bin/env python3
"""Task Router R0 隔离验收：真实 agent（claude/sonnet）下的七个场景。

用法（只在隔离实例上跑，绝不指向线上 7331）：

    python3 e2e/test_task_router_r0.py \
        --base http://127.0.0.1:7432/mindfs \
        --user <隔离账户 id> --root <隔离 root> \
        --out <证据 json 路径>

七个场景：
  1. 简单实质问题：Router 转交执行并给出实质回复。
  2. debug / 新功能 / 单步任务路径匹配：决策路由到正确的 workflow。
  3. 关键信息缺失 → ask_user：问题落为 pending ask 待办。
  4. specified / disabled 严格绕过 Router：不产生决策，旧路径照常执行。
  5. 活动 Run 中补充留言：不丢失、被处理；gate 等待不写成可见失败。
  6. Router 超时回退：单次回退、不重复执行、取消后无残留。
  7. 同任务消息排队：两条留言都落库、顺序不乱、各自成轮。

G-WTQ 契约（2026-12-22）：留言真值 = message_queue（POST/GET/DELETE
/api/tasks/{id}/messages）；历史回复与用户消息 = /router-session/transcript；
问题/审批 = pending_asks 投影 + 统一作答端点；say 正文的耐久公开归宿 =
decision_detail.actions。旧 /activities 活动行一律不再作为证据；
deliver_to_active_run 已退役，节点投递用 send_to_node / 留言消费确认。
"""

from __future__ import annotations

import argparse
import json
import sys
import time
import traceback
import urllib.error
import urllib.parse
import urllib.request

BODY_LIMIT = 300
DECISION_TIMEOUT = 240
EXEC_TIMEOUT = 300
CANCEL_SETTLE_TIMEOUT = 60
POLL_INTERVAL = 2.0

SCENARIO_NAMES = {
    1: "简单实质问题",
    2: "debug/新功能/单步任务路径匹配",
    3: "关键信息缺失 → ask_user",
    4: "specified/disabled 绕过 Router",
    5: "活动 Run 中补充留言",
    6: "Router 错误/超时/非法动作",
    7: "同任务消息排队",
}


def clip(text, limit=BODY_LIMIT):
    text = (text or "").strip()
    if len(text) <= limit:
        return text
    return text[:limit] + "…"


class ApiError(RuntimeError):
    def __init__(self, status, path, body):
        super().__init__(f"{status} {path}: {body}")
        self.status = status
        self.path = path
        self.body = body


class Client:
    def __init__(self, base, user, root, request_timeout=60):
        self.base = base.rstrip("/")
        self.user = user
        self.root = root
        self.timeout = request_timeout

    def url(self, path):
        joiner = "?" if "?" in path else "&"
        return f"{self.base}{path}{joiner}user_id={urllib.parse.quote(self.user)}"

    def call(self, method, path, payload=None):
        data = None if payload is None else json.dumps(payload).encode()
        req = urllib.request.Request(
            self.url(path), data=data, method=method,
            headers={"Content-Type": "application/json"},
        )
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read().decode()
                return resp.status, json.loads(raw) if raw else {}
        except urllib.error.HTTPError as err:
            raw = err.read().decode()
            raise ApiError(err.code, path, clip(raw, 500)) from err

    def try_call(self, method, path, payload=None):
        try:
            return self.call(method, path, payload)
        except ApiError as err:
            return err.status, {"error": err.body}

    # ── 任务与留言 ───────────────────────────────────────────────────────────

    def create_task(self, name):
        _, detail = self.call(
            "POST",
            "/api/tasks",
            {
                "root_id": self.root,
                "input": "",
                "name": name,
                "create_worktree": False,
                "start_immediately": False,
            },
        )
        task = detail.get("task") or {}
        if not task.get("id"):
            raise ApiError(0, "/api/tasks", f"missing task id: {detail}")
        return task["id"]

    def task(self, task_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}?root_id={urllib.parse.quote(self.root)}")
        return resp.get("task") or resp

    def post_message(self, task_id, body, choice="empty", version_id=None):
        payload = {"root_id": self.root, "body": body, "workflow_choice": choice}
        if version_id:
            payload["workflow_version_id"] = version_id
        _, resp = self.call("POST", f"/api/tasks/{task_id}/messages", payload)
        return resp.get("message") or {}

    def messages(self, task_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}/messages?root_id={urllib.parse.quote(self.root)}")
        return resp.get("messages") or []

    def cancel_message(self, task_id, message_id):
        _, resp = self.call(
            "DELETE", f"/api/tasks/{task_id}/messages/{message_id}?root_id={urllib.parse.quote(self.root)}"
        )
        return resp.get("cancelled")

    def pending_asks(self, task_id):
        return self.task(task_id).get("pending_asks") or []

    # ── Router 决策与对话 ────────────────────────────────────────────────────

    def decisions(self, task_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}/router/decisions?root_id={urllib.parse.quote(self.root)}&limit=50")
        return resp.get("decisions") or []

    def decision_detail(self, task_id, decision_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}/router/decisions/{decision_id}?root_id={urllib.parse.quote(self.root)}")
        return resp.get("decision") or resp

    def transcript(self, task_id):
        """Router 会话转录；还没有 Router 会话（404）时返回 None。"""
        _, resp = self.try_call(
            "GET", f"/api/tasks/{task_id}/router-session/transcript?root_id={urllib.parse.quote(self.root)}"
        )
        return resp if isinstance(resp, dict) and resp.get("turns") is not None else None

    def node_runs(self, task_id):
        _, resp = self.try_call("GET", f"/api/tasks/{task_id}/runflow/nodes?root_id={urllib.parse.quote(self.root)}")
        if isinstance(resp, dict):
            return resp.get("runflow_nodes") or []
        return []

    def engine(self, task_id):
        _, resp = self.try_call("GET", f"/api/tasks/{task_id}/engine?root_id={urllib.parse.quote(self.root)}")
        return resp or {}

    def cancel_task(self, task_id):
        try:
            self.call("POST", f"/api/tasks/{task_id}/cancel", {"root_id": self.root})
            return True
        except ApiError as err:
            return f"cancel failed: {clip(str(err), 160)}"

    # ── workflow 目录 ───────────────────────────────────────────────────────

    def workflow_catalog(self):
        _, resp = self.call("GET", "/api/workflows/available")
        return resp.get("workflows") or []

    def published_versions(self):
        _, resp = self.call("GET", "/api/workflows/published")
        return resp.get("items") or []


def pick_workflow(catalog, keywords):
    for wf in catalog:
        text = f"{wf.get('name') or ''} {wf.get('description') or ''}".lower()
        if any(k.lower() in text for k in keywords):
            return wf
    return None


def latest_version(items, workflow_id):
    best = None
    for item in items:
        if item.get("workflow_id") != workflow_id:
            continue
        if best is None or str(item.get("published_at") or "") > str(best.get("published_at") or ""):
            best = item
    return (best or {}).get("version") or (best or {}).get("id")


def wait_for(fetch, predicate, timeout, interval=POLL_INTERVAL, what=""):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = fetch()
        if predicate(last):
            return last
        time.sleep(interval)
    raise TimeoutError(f"timeout waiting for {what}; last={clip(json.dumps(last, ensure_ascii=False, default=str), 300)}")


def find_decision(client, task_id, message_id, timeout):
    """等这条留言的 Router 决策：新运行时 trigger_ref=留言 ID，旧行兼容 user_activity_id。"""
    def fetch():
        for dec in client.decisions(task_id):
            if dec.get("trigger_ref") == message_id or dec.get("user_activity_id") == message_id:
                return dec
        return None

    return wait_for(
        fetch,
        lambda d: d is not None and d.get("status") not in ("applying", "shadow"),
        timeout,
        what=f"decision for {message_id}",
    )


def node_settled(node):
    """节点已离开执行态：终态，或 pending_reason=awaiting_*（等用户）。Node 仅 6 态（G-WTQ）。"""
    status = node.get("status")
    if status in ("success", "fail", "cancelled", "skipped"):
        return True
    return str(node.get("pending_reason") or "").startswith("awaiting")


def reply_texts(client, task_id, decision_id=None):
    """本轮回复的公开耐久归宿：say 动作正文、转录 assistant 回合、节点产出。

    G-WTQ 后回复不再落活动行：say 正文在 decision_detail.actions，对话面在
    Router 会话转录，执行面在节点产出（node_runs.output / run.node_outputs）。
    """
    texts = []
    if decision_id:
        try:
            detail = client.decision_detail(task_id, decision_id)
        except ApiError:
            detail = {}
        for action in detail.get("actions") or []:
            if action.get("kind") == "say":
                body = (action.get("body") or "").strip()
                if body:
                    texts.append(body)
    data = client.transcript(task_id) or {}
    for turn in data.get("turns") or []:
        if turn.get("role") == "assistant":
            text = (turn.get("text") or "").strip()
            if text:
                texts.append(text)
    for node in client.node_runs(task_id):
        for text in _output_texts(node.get("output") or {}):
            texts.append(text)
    _, run = client.try_call("GET", f"/api/tasks/{task_id}/runflow?root_id={urllib.parse.quote(client.root)}")
    if isinstance(run, dict):
        run = run.get("run") or {}
        for outputs in (run.get("node_outputs") or {}).values():
            for text in _output_texts(outputs or {}):
                texts.append(text)
    return texts


def _output_texts(output):
    texts = []
    for key in ("text", "result", "summary", "output"):
        value = output.get(key)
        if isinstance(value, str) and value.strip():
            texts.append(value.strip())
    return texts


def message_ids(client, task_id):
    return [m.get("id") for m in client.messages(task_id)]


def is_model_unavailable(decisions):
    text = json.dumps(decisions, ensure_ascii=False).lower()
    return "400" in text and ("model" in text or "not found" in text or "invalid" in text)


def result(scenario, passed, evidence, latency_ms, notes="", status=None):
    return {
        "scenario": scenario,
        "name": SCENARIO_NAMES[scenario],
        "status": status or ("pass" if passed else "fail"),
        "passed": passed,
        "latency_ms": latency_ms,
        "notes": notes,
        "evidence": evidence,
    }


# ── 场景 1：简单实质问题 ────────────────────────────────────────────────────


def scenario_simple_question(client):
    started = time.time()
    task_id = client.create_task("T4-S1 简单实质问题")
    body = "请用一两句话解释：Go 的 goroutine 和操作系统线程有什么区别？"
    msg = client.post_message(task_id, body)
    decision = find_decision(client, task_id, msg["id"], DECISION_TIMEOUT)

    wants_execution = bool(set(decision.get("action_kinds") or []) & {"message_agent", "run_workflow"})
    run_timeout = ""
    nodes = []
    if wants_execution:
        try:
            wait_for(
                lambda: client.node_runs(task_id),
                lambda runs: bool(runs) and all(node_settled(r) for r in runs),
                EXEC_TIMEOUT,
                what="workflow run terminal",
            )
        except TimeoutError as err:
            run_timeout = clip(str(err), 400)
        nodes = client.node_runs(task_id)

    replies = reply_texts(client, task_id, decision["id"])
    substantive = any(len(text) >= 10 for text in replies)
    passed = wants_execution and substantive
    evidence = {
        "task_id": task_id,
        "request": body,
        "message_id": msg.get("id"),
        "decision": {
            "id": decision.get("id"),
            "status": decision.get("status"),
            "action_kinds": decision.get("action_kinds"),
            "latency_ms": decision.get("latency_ms"),
            "error": clip(decision.get("error") or ""),
        },
        "actions": [
            {
                "kind": a.get("kind"),
                "workflow_id": a.get("workflow_id"),
                "body": clip(a.get("body") or a.get("question") or ""),
            }
            for a in (client.decision_detail(task_id, decision["id"]).get("actions") or [])
        ],
        "replies": [clip(text) for text in replies],
        "run_timeout": run_timeout,
        "node_runs": [{"graph_node_id": n.get("graph_node_id"), "status": n.get("status")} for n in nodes],
    }
    notes = "" if passed else "期望：Router 转交执行并给出实质回复；实际见 evidence。"
    return result(1, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 2：debug / 新功能 / 单步任务路径匹配 ──────────────────────────────


def scenario_path_matching(client, catalog, versions):
    started = time.time()
    debug = pick_workflow(catalog, ("debug", "排查", "问题"))
    feature = pick_workflow(catalog, ("feature", "开发", "功能"))
    if not debug or not feature:
        return result(
            2,
            False,
            {"catalog": [{"id": w.get("id"), "name": w.get("name"), "description": clip(w.get("description") or "", 120)} for w in catalog]},
            0,
            "缺少 debug 或 feature workflow",
            status="blocked",
        )

    cases = [
        ("debug", debug, "请用「问题排查」流程看一下：保存配置时偶尔出现超时告警。"),
        ("feature", feature, "我要加一个导出功能：把当前看板数据导出成 CSV。"),
        ("single_step", debug, "帮我确认一下这个改动会影响哪些文件，先不要动手。"),
    ]
    evidence = []
    all_pass = True
    for label, wf, body in cases:
        case_started = time.time()
        task_id = client.create_task(f"T4-S2 {label}")
        msg = client.post_message(task_id, body)
        case = {"label": label, "task_id": task_id, "request": body}
        try:
            decision = find_decision(client, task_id, msg["id"], DECISION_TIMEOUT)
            detail = client.decision_detail(task_id, decision["id"])
            actions = detail.get("actions") or []
            chosen = next((a for a in actions if a.get("kind") == "run_workflow"), None)
            matched = bool(chosen) and chosen.get("workflow_id") == wf.get("id")
            case["decision"] = {
                "id": decision.get("id"),
                "status": decision.get("status"),
                "action_kinds": decision.get("action_kinds"),
                "latency_ms": decision.get("latency_ms"),
            }
            case["actions"] = [
                {"kind": a.get("kind"), "workflow_id": a.get("workflow_id"), "body": clip(a.get("body") or "")}
                for a in actions
            ]
            case["matched"] = matched
            case["passed"] = matched
            if matched:
                try:
                    wait_for(
                        lambda: client.node_runs(task_id),
                        lambda runs: bool(runs) and all(node_settled(r) for r in runs),
                        EXEC_TIMEOUT,
                        what="workflow run terminal",
                    )
                except TimeoutError:
                    pass
                case["node_runs"] = [
                    {"graph_node_id": n.get("graph_node_id"), "status": n.get("status")}
                    for n in client.node_runs(task_id)
                ]
        except TimeoutError as err:
            case["error"] = clip(str(err), 400)
            case["passed"] = False
        case["latency_ms"] = int((time.time() - case_started) * 1000)
        evidence.append(case)
        all_pass = all_pass and case["passed"]

    available = [{"id": w.get("id"), "name": w.get("name"), "description": clip(w.get("description") or "", 120)} for w in catalog]
    notes = "" if all_pass else "路径选择与描述不匹配；见 evidence.actions。"
    return result(2, all_pass, {"workflows": available, "cases": evidence}, int((time.time() - started) * 1000), notes)


# ── 场景 3：关键信息缺失 → ask_user ────────────────────────────────────────


def scenario_ask_user(client):
    started = time.time()
    task_id = client.create_task("T4-S3 信息缺失")
    body = "帮我把它按之前说的改一下，然后跟上次一样处理。"
    msg = client.post_message(task_id, body)
    decision = find_decision(client, task_id, msg["id"], DECISION_TIMEOUT)
    detail = client.decision_detail(task_id, decision["id"])
    kinds = set(decision.get("action_kinds") or [])
    ask_action = next((a for a in (detail.get("actions") or []) if a.get("kind") == "ask_user"), None)

    # G-WTQ 后提问的真值是 pending_asks 投影（kind=question），不再落提问活动行。
    asks = client.pending_asks(task_id)
    question_asks = [a for a in asks if a.get("kind") == "question"]
    ask_id = (ask_action or {}).get("ask_id")
    matching = next((a for a in question_asks if ask_id and a.get("id") == ask_id), None)
    visible = matching or (question_asks[0] if question_asks else None)
    questions = (visible or {}).get("questions") or []
    asking = bool(questions) or bool((visible or {}).get("action_summary"))
    passed = "ask_user" in kinds and asking
    evidence = {
        "task_id": task_id,
        "request": body,
        "decision": {
            "id": decision.get("id"),
            "status": decision.get("status"),
            "action_kinds": decision.get("action_kinds"),
            "latency_ms": decision.get("latency_ms"),
        },
        "actions": [
            {"kind": a.get("kind"), "question": clip(a.get("question") or ""), "options": a.get("options"), "ask_id": a.get("ask_id")}
            for a in (detail.get("actions") or [])
        ],
        "pending_ask": {
            "id": (visible or {}).get("id"),
            "source": (visible or {}).get("source"),
            "kind": (visible or {}).get("kind"),
            "questions": questions,
            "action_summary": clip((visible or {}).get("action_summary") or ""),
        },
    }
    notes = "" if passed else "期望出现 ask_user 且问题指向缺失信息；实际见 evidence。"
    return result(3, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 4：specified / disabled 严格绕过 Router ───────────────────────────


def scenario_bypass(client, versions):
    started = time.time()
    debug = pick_workflow(client.workflow_catalog(), ("debug", "排查", "问题"))
    version_id = latest_version(versions, (debug or {}).get("id")) if debug else None
    if not version_id:
        return result(4, False, {"catalog": [w.get("id") for w in client.workflow_catalog()]}, 0, "缺少可指定的 workflow 版本", status="blocked")

    # d) 显式不用 workflow：不产生 Router 决策，留言直接进内置单节点回合。
    disabled_task = client.create_task("T4-S4 disabled 绕过")
    d_msg = client.post_message(disabled_task, "你好，请简单确认你已收到这条消息。", choice="disabled")
    consumed = True
    try:
        wait_for(lambda: message_ids(client, disabled_task), lambda ids: d_msg["id"] not in ids, 120, what="disabled message consumed")
    except TimeoutError:
        consumed = False
    d_decisions = client.decisions(disabled_task)
    d_bypassed = not d_decisions
    d_run = run_of(client, disabled_task)
    d_nodes = client.node_runs(disabled_task)

    # e) 显式指定 workflow：不产生 Router 决策，直接按版本执行。
    specified_task = client.create_task("T4-S4 specified 绕过")
    s_msg = client.post_message(
        specified_task,
        "执行一次问题排查流程：检查登录失败的常见原因。",
        choice="specified",
        version_id=version_id,
    )
    try:
        wait_for(
            lambda: client.node_runs(specified_task),
            lambda runs: bool(runs) and all(node_settled(r) for r in runs),
            EXEC_TIMEOUT,
            what="specified workflow run terminal",
        )
    except TimeoutError:
        pass
    s_decisions = client.decisions(specified_task)
    s_bypassed = not s_decisions
    s_nodes = client.node_runs(specified_task)
    s_run = run_of(client, specified_task)

    passed = d_bypassed and consumed and s_bypassed and bool(s_nodes)
    evidence = {
        "version_id": version_id,
        "disabled": {
            "task_id": disabled_task,
            "message_id": d_msg.get("id"),
            "decisions": len(d_decisions),
            "bypassed": d_bypassed,
            "consumed": consumed,
            "run": {"id": (d_run or {}).get("id"), "workflow_id": (d_run or {}).get("workflow_id")},
            "node_runs": [{"graph_node_id": n.get("graph_node_id"), "status": n.get("status")} for n in d_nodes],
        },
        "specified": {
            "task_id": specified_task,
            "message_id": s_msg.get("id"),
            "decisions": len(s_decisions),
            "bypassed": s_bypassed,
            "run": {"id": (s_run or {}).get("id"), "workflow_id": (s_run or {}).get("workflow_id")},
            "node_runs": [{"graph_node_id": n.get("graph_node_id"), "status": n.get("status")} for n in s_nodes],
        },
    }
    notes = "" if passed else "期望两条留言都不产生 Router 决策且旧路径照常执行；实际见 evidence。"
    return result(4, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 5：活动 Run 中补充留言 ────────────────────────────────────────────


def scenario_active_run(client, versions):
    started = time.time()
    slow = pick_workflow(client.workflow_catalog(), ("slow", "长任务"))
    gate = pick_workflow(client.workflow_catalog(), ("gate", "审批", "人工"))
    slow_version = latest_version(versions, (slow or {}).get("id")) if slow else None
    gate_version = latest_version(versions, (gate or {}).get("id")) if gate else None
    if not slow_version:
        return result(5, False, {"catalog": [w.get("id") for w in client.workflow_catalog()]}, 0, "缺少长任务 workflow 版本，无法构造活动 Run", status="blocked")

    task_id = client.create_task("T4-S5 活动 Run 补充留言")
    client.post_message(task_id, "执行长任务：等待 40 秒后报告完成。", choice="specified", version_id=slow_version)
    try:
        runs = wait_for(
            lambda: client.node_runs(task_id),
            lambda rs: [r for r in rs if r.get("status") == "running" and r.get("session_key")],
            EXEC_TIMEOUT,
            what="single active agent node",
        )
    except TimeoutError as err:
        return result(5, False, {"task_id": task_id, "request": {"body": "执行长任务：等待 40 秒后报告完成。", "workflow_version_id": slow_version}, "error": clip(str(err), 400)}, int((time.time() - started) * 1000), "未能构造唯一活动 Agent 节点，deliver 分支未运行", status="blocked")

    active = next(r for r in runs if r.get("status") == "running" and r.get("session_key"))

    # 5A 活动 Run 中的补充留言：等它收口（Run 活动期排队，节点收尾后成轮）。
    # G-WTQ 后 deliver_to_active_run 已退役：是否送进节点会话由 Router 决定
    # （send_to_node 等），判据改为「留言被消费 + 决策收口」= 不丢失、被处理。
    user2 = client.post_message(task_id, "补充：请在完成后顺便说明耗时。")
    decision = find_decision(client, task_id, user2["id"], DECISION_TIMEOUT)
    detail = client.decision_detail(task_id, decision["id"])
    kinds = set(decision.get("action_kinds") or [])
    consumed = True
    try:
        wait_for(lambda: message_ids(client, task_id), lambda ids: user2["id"] not in ids, CANCEL_SETTLE_TIMEOUT, what="supplement consumed")
    except TimeoutError:
        consumed = False
    steered = [
        {"node_run_id": a.get("node_run_id"), "node_id": a.get("node_id")}
        for a in (detail.get("actions") or [])
        if a.get("kind") == "send_to_node"
    ]
    steered_active = any(s.get("node_run_id") == active.get("id") for s in steered)
    delivered = bool(consumed) and decision.get("status") not in (None, "", "applying", "shadow")

    # 5B 唯一活动节点 = 等待审批：进展提问不得把等待写成可见失败。
    gate_task = client.create_task("T4-S5 gate 等待解释")
    gate_evidence = {"task_id": gate_task, "has_gate_workflow": bool(gate_version)}
    gate_passed = True
    if gate_version:
        client.post_message(gate_task, "发起一次需要人工审批的流程。", choice="specified", version_id=gate_version)
        try:
            wait_for(
                lambda: client.node_runs(gate_task),
                lambda rs: any(r.get("status") == "pending" and r.get("pending_reason") == "awaiting_approval" for r in rs),
                EXEC_TIMEOUT,
                what="gate node awaiting_approval",
            )
        except TimeoutError:
            gate_evidence["gate_node"] = None
            gate_passed = False
        gate_nodes = client.node_runs(gate_task)
        gate_node = next((r for r in gate_nodes if r.get("pending_reason") == "awaiting_approval"), None)
        # G-WTQ 后等待审批的真值是 workflow_gate 待办，不再落 gate 活动卡。
        gate_asks = [a for a in client.pending_asks(gate_task) if a.get("source") == "workflow_gate"]
        gate_evidence["gate_node"] = {
            "id": (gate_node or {}).get("id"),
            "status": (gate_node or {}).get("status"),
            "pending_reason": (gate_node or {}).get("pending_reason"),
        }
        gate_evidence["gate_ask"] = {
            "id": (gate_asks[0] or {}).get("id"),
            "kind": (gate_asks[0] or {}).get("kind"),
            "action_summary": clip((gate_asks[0] or {}).get("action_summary") or ""),
        } if gate_asks else None
        g_user = client.post_message(gate_task, "现在进展怎么样？")
        try:
            gate_decision = find_decision(client, gate_task, g_user["id"], DECISION_TIMEOUT)
            gate_detail = client.decision_detail(gate_task, gate_decision["id"])
        except TimeoutError as err:
            gate_evidence["progress_decision"] = None
            gate_evidence["progress_error"] = clip(str(err), 300)
            gate_passed = False
            gate_decision = {}
        gate_kinds = set(gate_decision.get("action_kinds") or [])
        gate_replies = reply_texts(client, gate_task, gate_decision.get("id"))
        visible_reply = any(len(text) >= 5 for text in gate_replies)
        gate_evidence["progress_decision"] = {
            "id": gate_decision.get("id"),
            "status": gate_decision.get("status"),
            "action_kinds": gate_decision.get("action_kinds"),
            "latency_ms": gate_decision.get("latency_ms"),
            "error": clip(gate_decision.get("error") or ""),
        }
        gate_evidence["actions"] = [
            {"kind": a.get("kind"), "body": clip(a.get("body") or ""), "question": clip(a.get("question") or "")}
            for a in (gate_detail.get("actions") or [])
        ]
        gate_evidence["visible_reply"] = [clip(text) for text in gate_replies]
        gate_evidence["router_explained_directly"] = bool(gate_kinds & {"ask_user", "say"})
        # 等待必须保持「待办 + 节点停放」，不得被写成失败节点或失败任务。
        gate_task_status = client.task(gate_task).get("status")
        gate_evidence["gate_task_status"] = gate_task_status
        gate_not_failed = (
            (gate_node or {}).get("status") == "pending"
            and gate_task_status not in ("failed", "cancelled")
            and bool(gate_asks)
        )
        gate_passed = gate_passed and visible_reply and gate_not_failed

    passed = delivered and gate_passed
    evidence = {
        "task_id": task_id,
        "active_node": {"id": active.get("id"), "graph_node_id": active.get("graph_node_id"), "session_key": active.get("session_key")},
        "supplement": {
            "message_id": user2.get("id"),
            "decision": {
                "id": decision.get("id"),
                "status": decision.get("status"),
                "action_kinds": decision.get("action_kinds"),
                "latency_ms": decision.get("latency_ms"),
                "error": clip(decision.get("error") or ""),
            },
            "actions": [
                {"kind": a.get("kind"), "body": clip(a.get("body") or ""), "question": clip(a.get("question") or "")}
                for a in (detail.get("actions") or [])
            ],
            "consumed": bool(consumed),
            "steered_to_active_node": steered_active,
            "steer_actions": steered,
        },
        "gate": gate_evidence,
    }
    notes = ""
    if not delivered:
        notes = "期望：补充留言被消费且决策收口（不丢失、被处理）；实际见 evidence。"
    elif gate_evidence.get("router_explained_directly") is False:
        notes = (
            "5A（补充留言被处理）通过；5B 的可见解释未出现：进展提问没有给出可见回复，"
            "等待审批也没有保持为待办+节点停放。"
        )
    return result(5, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 7：同任务消息排队 ─────────────────────────────────────────────────


def scenario_queue(client):
    started = time.time()
    task_id = client.create_task("T4-S7 消息排队")
    body1 = "请用「问题排查」流程处理：登录按钮点击后没有任何反应。"
    body2 = "补充：这个问题只在移动端出现，桌面端正常。"
    user1 = client.post_message(task_id, body1)
    user2 = client.post_message(task_id, body2)

    decisions = {}
    for msg in (user1, user2):
        decisions[msg["id"]] = find_decision(client, task_id, msg["id"], DECISION_TIMEOUT)
    d1 = decisions[user1["id"]]
    d2 = decisions[user2["id"]]
    detail2 = client.decision_detail(task_id, d2["id"])
    brief2 = detail2.get("brief") or {}
    # 第二条决策能看到第一条之后的状态：brief 的执行水位（Run 派生，活动行退役后仍在）。
    saw_state = bool(brief2.get("latest_run")) or bool(brief2.get("active_execution")) or bool(brief2.get("delivery"))
    # 两条留言都落库且各自成轮：trigger_ref 分别命中 = 没丢、没合并。
    triggered = {d.get("trigger_ref") for d in (d1, d2)}
    not_lost = user1["id"] in triggered and user2["id"] in triggered
    applied = d1.get("status") not in (None, "", "applying", "shadow") and d2.get("status") not in (None, "", "applying", "shadow")
    ordered = str(d1.get("created_at") or "") <= str(d2.get("created_at") or "")
    passed = not_lost and saw_state and applied and ordered and d1.get("status") == "applied" and d2.get("status") == "applied"
    evidence = {
        "task_id": task_id,
        "requests": [body1, body2],
        "message_ids": [user1.get("id"), user2.get("id")],
        "decisions": [
            {"id": d.get("id"), "status": d.get("status"), "trigger_ref": d.get("trigger_ref"),
             "action_kinds": d.get("action_kinds"), "created_at": d.get("created_at")}
            for d in (d1, d2)
        ],
        "not_lost": not_lost,
        "saw_state": saw_state,
        "ordered": ordered,
        "brief2_keys": sorted(brief2.keys()),
    }
    notes = ""
    if passed:
        notes = "排队语义成立；brief 状态可见性见 evidence.brief2_keys。"
    elif not passed:
        notes = "期望：两条留言都已落库、第二条决策能看到第一条后的状态、顺序不乱。实际见 evidence。"
    return result(7, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 6：Router 错误/超时/非法动作 ──────────────────────────────────────


def run_of(client, task_id):
    _, resp = client.try_call("GET", f"/api/tasks/{task_id}/runflow?root_id={urllib.parse.quote(client.root)}")
    if isinstance(resp, dict):
        return resp.get("run") or {}
    return {}


def scenario_fallback_timeout(client, induction):
    started = time.time()
    task_id = client.create_task("T4-S6 超时回退")
    body = "请用「问题排查」流程看一下：保存配置时偶尔出现超时告警。"
    msg = client.post_message(task_id, body)
    try:
        decision = find_decision(client, task_id, msg["id"], 150)
    except TimeoutError as err:
        return result(6, False, {"task_id": task_id, "request": body, "induction": induction, "error": clip(str(err), 400)}, int((time.time() - started) * 1000), "未观察到回退决策", status="blocked")

    fallback = decision.get("status") == "fallback"
    # 回退后的执行：留言被消费（旧路径照常接走），不重复成轮。
    consumed = True
    try:
        wait_for(lambda: message_ids(client, task_id), lambda ids: msg["id"] not in ids, 120, what="fallback message consumed")
    except TimeoutError:
        consumed = False
    run = run_of(client, task_id)
    nodes = client.node_runs(task_id)
    all_decisions = client.decisions(task_id)
    single_execution = len(all_decisions) == 1

    cancel_status = client.cancel_task(task_id)
    stuck = []
    try:
        wait_for(
            lambda: client.node_runs(task_id),
            lambda rs: not any(r.get("status") == "running" for r in rs),
            CANCEL_SETTLE_TIMEOUT,
            what="no node left running after cancel",
        )
    except TimeoutError:
        stuck = [r for r in client.node_runs(task_id) if r.get("status") == "running"]
    task_status = client.task(task_id).get("status")

    passed = fallback and consumed and single_execution and not stuck
    evidence = {
        "task_id": task_id,
        "request": body,
        "induction": induction,
        "decision": {
            "id": decision.get("id"),
            "status": decision.get("status"),
            "action_kinds": decision.get("action_kinds"),
            "latency_ms": decision.get("latency_ms"),
            "error": clip(decision.get("error") or ""),
        },
        "fallback": fallback,
        "consumed": consumed,
        "single_execution": single_execution,
        "decision_count": len(all_decisions),
        "run": {"id": run.get("id"), "workflow_id": run.get("workflow_id")},
        "node_runs": [{"graph_node_id": n.get("graph_node_id"), "status": n.get("status")} for n in nodes],
        "cancel": cancel_status,
        "task_status": task_status,
        "stuck_nodes": stuck,
    }
    notes = "" if passed else "期望：单次回退、留言被接走、不重复执行；实际见 evidence。"
    if stuck:
        notes = "取消收尾后仍有节点停在 running：" + json.dumps(stuck, ensure_ascii=False)
    return result(6, passed, evidence, int((time.time() - started) * 1000), notes)


# ── 编排 ────────────────────────────────────────────────────────────────────


def run_scenarios(client, only):
    catalog = client.workflow_catalog()
    versions = client.published_versions()
    results = []
    runners = {
        1: lambda: scenario_simple_question(client),
        2: lambda: scenario_path_matching(client, catalog, versions),
        3: lambda: scenario_ask_user(client),
        4: lambda: scenario_bypass(client, versions),
        5: lambda: scenario_active_run(client, versions),
        6: lambda: scenario_fallback_timeout(client, "router.turn_timeout=1（外部配置，运行前设置）"),
        7: lambda: scenario_queue(client),
    }
    for scenario in only:
        name = SCENARIO_NAMES[scenario]
        print(f"[R0] scenario {scenario}: {name} …", flush=True)
        try:
            results.append(runners[scenario]())
        except Exception as err:  # noqa: BLE001
            results.append(result(scenario, False, {"error": clip(str(err), 500), "traceback": clip(traceback.format_exc(), 800)}, 0, "场景执行异常"))
    return results


def latencies(results):
    samples = sorted(r["latency_ms"] for r in results if r.get("latency_ms"))
    if not samples:
        return {"samples": 0, "p50_ms": None, "p95_ms": None}
    p50 = samples[len(samples) // 2]
    p95 = samples[min(len(samples) - 1, int(len(samples) * 0.95))]
    out = {"samples": len(samples), "p50_ms": p50}
    if len(samples) < 3:
        out["p95_ms"] = None
        out["note"] = "样本不足（<3），不报 p95"
    else:
        out["p95_ms"] = p95
    return out


def main(argv=None):
    parser = argparse.ArgumentParser(description="Task Router R0 隔离验收")
    parser.add_argument("--base", required=True, help="隔离实例 base，如 http://127.0.0.1:7432/mindfs")
    parser.add_argument("--user", required=True, help="隔离账户 id")
    parser.add_argument("--root", required=True, help="隔离 root id")
    parser.add_argument("--out", default="", help="结果 JSON 输出路径")
    parser.add_argument("--scenario", default="", help="只跑某些场景，逗号分隔（1-7）")
    args = parser.parse_args(argv)
    if ":7331" in args.base:
        print("拒绝：R0 只允许打隔离实例，不能指向线上 7331", file=sys.stderr)
        return 2
    only = [int(s) for s in args.scenario.split(",") if s.strip()] if args.scenario else list(SCENARIO_NAMES)
    client = Client(args.base, args.user, args.root)
    results = run_scenarios(client, only)
    all_decisions = []
    for r in results:
        decision = (r.get("evidence") or {}).get("decision")
        if decision:
            all_decisions.append(decision)
    failed = sum(1 for r in results if not r["passed"])
    blocked = sum(1 for r in results if r.get("status") == "blocked")
    payload = {
        "base": args.base,
        "root": args.root,
        "latency": latencies(results),
        "results": results,
        "summary": {"total": len(results), "failed": failed, "blocked": blocked},
    }
    if args.out:
        with open(args.out, "w", encoding="utf-8") as fh:
            json.dump(payload, fh, ensure_ascii=False, indent=2)
    else:
        print(json.dumps(payload, ensure_ascii=False, indent=2))
    if blocked and all(r.get("status") == "blocked" for r in results) and is_model_unavailable(all_decisions):
        return 2
    if failed:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())