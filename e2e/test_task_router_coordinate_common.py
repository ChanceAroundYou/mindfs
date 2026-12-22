#!/usr/bin/env python3
"""T10 验收脚本的共享层：HTTP 客户端、只读事件库、等待/取证工具。

`test_task_router_coordinate.py` 负责场景编排；本模块只放与场景无关的机械部分，
这样两个文件都能稳定留在 500 行硬线内（`docs/agent/rules/common/file-size.md`）。

边界：纯标准库；`DB` 只以 `mode=ro` 打开 SQLite；不做任何写操作。

G-WTQ 契约（2026-12-22）：`/api/tasks/{id}/activities`（GET/POST/单条/answer）与
`/human-gate` 已退役，e2e 只断言 404；用户留言真值是 message_queue
（POST/GET/DELETE `/messages`），对话历史经 `/router-session/transcript` 可见
（user 回合带 kind，Router 回复是 assistant 回合），提问/审批真值是任务
`pending_asks` 投影 + 统一作答端点 `POST /pending-asks/{askId}/answer`。
`task_activities` 只剩历史数据，e2e 一律不再拿活动行当证据。
"""

from __future__ import annotations

import json
import sqlite3
import time
import urllib.error
import urllib.parse
import urllib.request

BODY_LIMIT = 300
DECISION_TIMEOUT = 240
SETTLE_TIMEOUT = 300
POLL_INTERVAL = 3.0

# 内部 ID 前缀：汇报正文里出现即视为把内部标识泄露给用户。
INTERNAL_ID_PREFIXES = ("run-", "rdec_", "act_", "act-rtev-", "revt_", "task_", "revt-turn:")


def clip(text, limit=BODY_LIMIT):
    text = (text or "").strip()
    if len(text) <= limit:
        return text
    return text[:limit] + "…"


def has_internal_id(text):
    text = text or ""
    return any(prefix in text for prefix in INTERNAL_ID_PREFIXES)


class ApiError(Exception):
    def __init__(self, status, path, body):
        super().__init__(f"HTTP {status} on {path}: {body}")
        self.status = status
        self.path = path
        self.body = body


class Client:
    def __init__(self, base, user, root, request_timeout=120):
        self.base = base.rstrip("/")
        self.user = user
        self.root = root
        self.timeout = request_timeout

    def url(self, path):
        sep = "&" if "?" in path else "?"
        return f"{self.base}{path}{sep}user={urllib.parse.quote(self.user)}"

    def call(self, method, path, payload=None):
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        req = urllib.request.Request(self.url(path), data=data, method=method)
        req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return resp.status, json.loads(resp.read().decode("utf-8") or "{}")
        except urllib.error.HTTPError as err:
            raw = err.read().decode(errors="replace")
            raise ApiError(err.code, path, clip(raw, 600)) from None

    def try_call(self, method, path, payload=None):
        try:
            return self.call(method, path, payload)
        except ApiError as err:
            if err.status == 404:
                return None, None
            raise

    def health(self):
        try:
            with urllib.request.urlopen(self.base + "/api/health", timeout=15) as resp:
                return resp.status == 200
        except (urllib.error.URLError, OSError):
            return False

    # ── 任务 ────────────────────────────────────────────────────────────────
    def create_task(self, name):
        _, detail = self.call(
            "POST",
            "/api/tasks",
            {"root_id": self.root, "input": "", "name": name, "create_worktree": False, "start_immediately": False},
        )
        task = detail.get("task") or {}
        if not task.get("id"):
            raise ApiError(0, "/api/tasks", f"missing task id: {clip(str(detail), 400)}")
        return task["id"]

    def task(self, task_id):
        _, resp = self.call("GET", f"/api/tasks?root={urllib.parse.quote(self.root)}&limit=200")
        for item in resp.get("items") or []:
            task = item.get("task") or item
            if task.get("id") == task_id:
                return task
        return {}

    def pending_asks(self, task_id):
        return (self.task(task_id) or {}).get("pending_asks") or []

    # ── 夹具（workflow 建 + 发布）────────────────────────────────────────────
    def ensure_fixture(self, workflow_id, name, description, nodes, edges):
        self.try_call("DELETE", f"/api/workflows/{workflow_id}")
        graph = {"nodes": nodes, "edges": edges}
        _, resp = self.call("POST", "/api/workflows", {"workflow_id": workflow_id, "name": name,
                                                        "description": description, "graph": graph})
        version = resp.get("version_id") or resp.get("id")
        if not version:
            raise ApiError(200, "fixture", f"no version in {clip(str(resp), 200)}")
        self.call("PUT", f"/api/workflows/{workflow_id}/meta",
                  {"name": name, "description": description})
        _, pub = self.call("POST", f"/api/workflows/{workflow_id}/publish",
                           {"confirmed_revision": version})
        return pub.get("version_id") or version

    # ── 用户留言（message_queue 真值）────────────────────────────────────────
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
        _, resp = self.call("DELETE", f"/api/tasks/{task_id}/messages/{message_id}?root_id={urllib.parse.quote(self.root)}")
        return resp.get("cancelled")

    def transcript(self, task_id, before_seq=None, limit=None):
        """Router 会话转录；还没有 Router 会话（404）时返回 None。"""
        path = f"/api/tasks/{task_id}/router-session/transcript?root_id={urllib.parse.quote(self.root)}"
        if before_seq is not None:
            path += f"&before_seq={before_seq}"
        if limit is not None:
            path += f"&limit={limit}"
        _, resp = self.try_call("GET", path)
        return resp

    def transcript_texts(self, task_id):
        """[(role, kind, text)] —— 对话面的用户可见序列（assistant 回合无 kind）。"""
        data = self.transcript(task_id) or {}
        out = []
        for turn in data.get("turns") or []:
            role = str(turn.get("role") or "")
            if role not in ("user", "assistant"):
                continue
            text = str(turn.get("text") or "").strip()
            if not text:
                continue
            out.append((role, str(turn.get("kind") or ""), text))
        return out

    def answer_pending_ask(self, task_id, ask_id, action, note="", answers=None):
        payload = {"root_id": self.root, "action": action, "note": note}
        if answers:
            payload["answers"] = answers
        _, resp = self.call("POST", f"/api/tasks/{task_id}/pending-asks/{ask_id}/answer", payload)
        return resp.get("ask") or {}

    # ── Router 决策与节点 ────────────────────────────────────────────────────
    def decisions(self, task_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}/router-decisions?root_id={urllib.parse.quote(self.root)}&limit=50")
        return resp.get("decisions") or []

    def decision_detail(self, task_id, decision_id):
        _, resp = self.call("GET", f"/api/tasks/{task_id}/router-decisions/{decision_id}")
        return resp.get("decision") or resp

    def node_runs(self, task_id):
        _, resp = self.try_call("GET", f"/api/tasks/{task_id}/runflow/nodes?root_id={urllib.parse.quote(self.root)}")
        return (resp or {}).get("runflow_nodes") or []

    def router_status(self):
        _, resp = self.call("GET", "/api/router/status?root_id=" + urllib.parse.quote(self.root))
        return resp.get("router") or {}


class DB:
    """router_events / runflows / message_queue / pending_asks 的只读视图。"""

    def __init__(self, path):
        quoted = urllib.parse.quote(path)
        self.conn = sqlite3.connect(f"file:{quoted}?mode=ro", uri=True)
        self.conn.row_factory = sqlite3.Row

    def query(self, sql, params=()):
        return [dict(row) for row in self.conn.execute(sql, params).fetchall()]

    def query_one(self, sql, params=()):
        row = self.conn.execute(sql, params).fetchone()
        return dict(row) if row else None

    def close(self):
        self.conn.close()

    # ── 取证查询（全部只读）──────────────────────────────────────────────────
    def run_ids(self, task_id):
        return [
            row["id"]
            for row in self.query("SELECT id FROM runflows WHERE task_id = ? ORDER BY created_at ASC, id ASC",
                                  (task_id,))
        ]

    def decision_ids(self, task_id):
        return [row["id"] for row in self.query("SELECT id FROM router_decisions WHERE task_id = ?", (task_id,))]

    def message_ids(self, task_id):
        return [row["id"] for row in self.query("SELECT id FROM message_queue WHERE task_id = ?", (task_id,))]

    def pending_ask_rows(self, task_id):
        return self.query(
            "SELECT id, source, kind, status, action_kind, action_summary, session_key, "
            "question_text, option_labels, expires_at, created_at, updated_at "
            "FROM pending_asks WHERE task_id = ? ORDER BY created_at ASC, id ASC", (task_id,))

    def events(self, task_id=None):
        sql = (
            "SELECT id, task_id, run_id, kind, status, chain_depth, user_activity_id, turn_id,"
            " claimed_by, created_at, completed_at, last_error FROM router_events"
        )
        if task_id:
            return self.query(sql + " WHERE task_id = ? ORDER BY created_at ASC, id ASC", (task_id,))
        return self.query(sql + " ORDER BY created_at ASC, id ASC")

    def message_queue(self, task_id):
        """留言投递队列（G-WTQ 取代 continue_requests / outbox_items）。Router 通道
        幂等键 `comment:<message_id>`；投递完成后删行。"""
        return self.query(
            "SELECT id, task_id, target_kind, state, idempotency_key, node_run_id,"
            " target_session_key, body, created_at"
            " FROM message_queue WHERE task_id = ? ORDER BY seq ASC",
            (task_id,),
        )


def wait_for(fetch, predicate, timeout, what="", interval=POLL_INTERVAL):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = fetch()
        if predicate(last):
            return last
        time.sleep(interval)
    raise TimeoutError(
        f"timeout {timeout}s waiting for {what or 'condition'}; last="
        + clip(json.dumps(last, ensure_ascii=False, default=str), 600)
    )


# ── 等待器 ──────────────────────────────────────────────────────────────────
def wait_event_terminal(db, task_id, kind, timeout=SETTLE_TIMEOUT, run_id=None):
    def fetch():
        rows = [
            e for e in db.events(task_id)
            if e.get("kind") == kind and (run_id is None or e.get("run_id") == run_id)
        ]
        return rows[-1] if rows else None

    return wait_for(
        fetch,
        lambda e: e is not None and e.get("status") not in ("pending", "claimed"),
        timeout,
        what=f"router_events kind={kind} terminal",
    )


def wait_event_decision(client, task_id, trigger_kind, timeout=DECISION_TIMEOUT, trigger_ref=None):
    """等一条由运行期事件驱动的决策（`trigger_kind` 不是 user_message）。"""

    def fetch():
        for dec in client.decisions(task_id):
            if dec.get("trigger_kind") != trigger_kind:
                continue
            if trigger_ref and dec.get("trigger_ref") != trigger_ref:
                continue
            return dec
        return None

    return wait_for(
        fetch,
        lambda d: d is not None and d.get("status") not in ("applying", "shadow"),
        timeout,
        what=f"decision trigger_kind={trigger_kind}",
    )


def wait_decision(client, task_id, message_id, timeout=DECISION_TIMEOUT):
    """等这条留言的决策落到非过渡态（applying/shadow 不算完成）。

    新运行时决策的 trigger_ref 携带 message_queue 消息 ID（user_activity_id 为空）；
    旧运行时反过来。两个字段都认，调用方传 post_message 返回的 id 即可。
    """

    def fetch():
        for dec in client.decisions(task_id):
            if dec.get("trigger_ref") == message_id or dec.get("user_activity_id") == message_id:
                return dec
        return None

    return wait_for(
        fetch,
        lambda d: d is not None and d.get("status") not in ("applying", "shadow"),
        timeout,
        what=f"decision for message {message_id}",
    )


def wait_report_decision(client, task_id, kinds=("run_settled", "run_failed"), timeout=SETTLE_TIMEOUT):
    """等事件回合的汇报决策落到非过渡态（kinds 内任一）。

    这是「主动汇报」在公开面上的真值：汇报决策带动作，正文经 Router 会话转录
    可见。旧契约里等的是 bound_user_activity_id 的 progress 活动行，已退役。
    """

    def fetch():
        for dec in client.decisions(task_id):
            if dec.get("trigger_kind") not in kinds:
                continue
            if dec.get("status") in ("applying", "shadow"):
                continue
            return dec
        return None

    return wait_for(fetch, lambda d: d is not None, timeout, what="report decision (run_settled/run_failed)")


# ── 取证 helper ─────────────────────────────────────────────────────────────
def evidence_decisions(client, task_id):
    return [
        {
            "id": d.get("id"),
            "trigger_kind": d.get("trigger_kind"),
            "trigger_ref": d.get("trigger_ref"),
            "user_activity_id": d.get("user_activity_id"),
            "status": d.get("status"),
            "action_kinds": d.get("action_kinds"),
            "latency_ms": d.get("latency_ms"),
            "error": clip(d.get("error") or ""),
        }
        for d in client.decisions(task_id)
    ]


def evidence_report(client, task_id, kinds=("run_settled", "run_failed")):
    """事件回合汇报取证：最新一条事件决策 + 转录里的 assistant 回复尾段。"""
    report = None
    for dec in client.decisions(task_id):  # 列表按 created_at DESC，首条即最新
        if dec.get("trigger_kind") in kinds:
            report = {
                "id": dec.get("id"),
                "trigger_kind": dec.get("trigger_kind"),
                "status": dec.get("status"),
                "action_kinds": dec.get("action_kinds"),
            }
            break
    replies = [text for role, _kind, text in client.transcript_texts(task_id) if role == "assistant"]
    return {"decision": report, "assistant_turns": len(replies), "last_reply": clip(replies[-1] if replies else "")}


def evidence_events(db, task_id):
    return [
        {
            "id": ev.get("id"),
            "run_id": ev.get("run_id"),
            "kind": ev.get("kind"),
            "status": ev.get("status"),
            "chain_depth": ev.get("chain_depth"),
            "user_activity_id": ev.get("user_activity_id"),
            "created_at": ev.get("created_at"),
            "completed_at": ev.get("completed_at"),
            "last_error": clip(ev.get("last_error") or ""),
        }
        for ev in db.events(task_id)
    ]


def evidence_message_queue(db, task_id):
    """留言投递队列取证（G-WTQ：message_queue 取代 continue_requests / outbox）。"""
    return [
        {
            "id": r.get("id"),
            "target_kind": r.get("target_kind"),
            "state": r.get("state"),
            "idempotency_key": r.get("idempotency_key"),
            "node_run_id": r.get("node_run_id"),
            "target_session_key": r.get("target_session_key"),
            "body_excerpt": clip(r.get("body") or ""),
        }
        for r in db.message_queue(task_id)
    ]


def evidence_nodes(nodes):
    """节点运行取证。attempt / prev_attempt_id 已随唯一 Node 模型退役（G-WTQ）。"""
    return [
        {
            "node_id": n.get("id"),
            "graph_node_id": n.get("graph_node_id"),
            "status": n.get("status"),
            "pending_reason": n.get("pending_reason"),
            "agent": n.get("agent"),
            "session_key": n.get("session_key"),
            "output_excerpt": clip(json.dumps(n.get("output") or {}, ensure_ascii=False), 240),
        }
        for n in nodes
    ]


def say_bodies(client, task_id, decision_id):
    """决策详情里 say 动作的正文 —— Router 发言的持久公开真值。"""
    detail = client.decision_detail(task_id, decision_id)
    return [a.get("body") or "" for a in (detail.get("actions") or []) if a.get("kind") == "say"]


def gate_pending_ask(client, task_id):
    """HumanGate 停住时挂着的 workflow_gate 审批待办（pending_asks 真值）。"""
    for ask in client.pending_asks(task_id):
        if ask.get("source") == "workflow_gate" and ask.get("kind") == "approval":
            return ask
    return None


def node_by_id(nodes, graph_node_id):
    for node in nodes:
        if node.get("graph_node_id") == graph_node_id:
            return node
    return None


def node_settled(node):
    """节点已离开执行态：终态，或 pending_reason=awaiting_*（等用户）。Node 仅 6 态。"""
    if not node:
        return False
    if node.get("status") in ("success", "fail", "cancelled", "skipped"):
        return True
    return str(node.get("pending_reason") or "").startswith("awaiting")


def nodes_all_settled(nodes):
    return bool(nodes) and all(node_settled(n) for n in nodes)


def retired_route_status(client, path):
    """已退役路由的现状码（GET）；调用方按 404 断言。"""
    try:
        status, _ = client.call("GET", path)
        return status
    except ApiError as err:
        return err.status


def is_model_unavailable(text):
    text = (text or "").lower()
    markers = ("api key", "authentication", "unauthorized", "401", "model not found", "invalid api key",
               "credit balance")
    return any(m in text for m in markers)


def result(scenario, passed, evidence, latency_ms, notes="", status=None):
    return {
        "scenario": scenario,
        "pass": bool(passed),
        "status": status or ("pass" if passed else "fail"),
        "evidence": evidence,
        "latency_ms": latency_ms,
        "notes": notes,
    }