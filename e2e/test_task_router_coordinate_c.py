#!/usr/bin/env python3
"""T10 验收场景 C：失败与 HumanGate 都必须有明确说明。

从 `test_task_router_coordinate_ab.py` 再拆一层（500 行硬线）。夹具与机械层在
`test_task_router_coordinate_fixtures.py` / `test_task_router_coordinate_common.py`。

G-WTQ 契约：HumanGate 的「等谁、等什么」真值是 workflow_gate 来源的
pending ask（`ensureWorkflowGatePendingAsk` 已接线），批准走统一作答端点
`POST /pending-asks/{askId}/answer`；旧 `/human-gate` 端点只断言 404。
"""

from __future__ import annotations

import time

from test_task_router_coordinate_common import (
    ApiError,
    clip,
    evidence_decisions,
    evidence_events,
    evidence_nodes,
    gate_pending_ask,
    has_internal_id,
    node_by_id,
    node_settled,
    result,
    say_bodies,
    wait_decision,
    wait_event_decision,
    wait_event_terminal,
    wait_for,
)

EXEC_TIMEOUT = 300
GATE_TIMEOUT = 240
SETTLE_TIMEOUT = 300

C1_PROMPT = (
    "用 workflow 跑一遍：第一个节点调用一个本仓库里不存在的命令 "
    "definitely_missing_cli_for_t10_c1，让它确定性失败，方便验收失败说明。"
)

C2_PROMPT = (
    "用 workflow 跑一遍，中间有一个人工审批节点：先输出一个方案，"
    "停下来等我批准，批准后再继续执行并把结果写出来。"
)


# ── 场景 C：失败与 gate → 明确说明 ─────────────────────────────────────────


def scenario_c_failure(client, db, fixture_versions):
    """子项 C1：确定性失败必须有明确说明，且事件终态 done。"""
    started = time.time()
    task_id = client.create_task("T10-C1 失败必须解释")
    checks = {}
    evidence = {"task_id": task_id}
    error = ""
    try:
        user = client.post_message(task_id, C1_PROMPT)
        evidence["user_message"] = {"id": user.get("id"), "state": user.get("state"),
                                    "body": clip(user.get("body"), 120)}
        decision = wait_decision(client, task_id, user["id"])
        kinds = set(decision.get("action_kinds") or [])
        evidence["decision"] = {"id": decision.get("id"), "trigger_kind": decision.get("trigger_kind"),
                                "status": decision.get("status"), "action_kinds": sorted(kinds)}
        checks["decision_applied"] = decision.get("status") == "applied"
        checks["decision_routes_workflow"] = "run_workflow" in kinds

        run_id = wait_for(lambda: (db.run_ids(task_id) or [None])[0],
                          lambda rid: rid is not None, EXEC_TIMEOUT, what="runflow row")
        evidence["run_id"] = run_id
        event = wait_event_terminal(db, task_id, "run_failed", EXEC_TIMEOUT, run_id=run_id)
        evidence["run_failed_event"] = {"id": event.get("id"), "status": event.get("status"),
                                        "last_error": clip(event.get("last_error") or "")}
        checks["run_failed_event_done"] = event.get("status") == "done"

        nodes = client.node_runs(task_id)
        evidence["nodes"] = evidence_nodes(nodes)
        checks["run_not_left_running"] = node_settled(node_by_id(nodes, "n1"))
        checks["failure_reason_recorded"] = bool((event.get("last_error") or "").strip()) or any(
            n.get("output") for n in nodes)

        # 失败说明的真值：run_failed 决策里的 say 动作正文（旧契约是 progress
        # 活动行，已随活动流退役）。
        failure_decision = wait_event_decision(client, task_id, "run_failed")
        evidence["failure_decision"] = {"id": failure_decision.get("id"),
                                        "status": failure_decision.get("status")}
        reports = say_bodies(client, task_id, failure_decision.get("id"))
        evidence["report"] = {"say_bodies": [clip(r, 200) for r in reports]}
        text = " ".join(reports)
        checks["report_exists"] = any(reports)
        checks["report_states_failure"] = any(w in text for w in ("失败", "没有跑通", "出错", "错误"))
        checks["report_has_no_internal_id"] = not has_internal_id(text)
    except TimeoutError as exc:
        error = str(exc)
        checks["timeout"] = False
    except Exception as exc:  # noqa: BLE001
        error = f"{type(exc).__name__}: {exc}"
        checks["error"] = False

    evidence["decisions"] = evidence_decisions(client, task_id)
    evidence["events"] = evidence_events(db, task_id)
    passed = all(checks.values()) and not error
    notes = ""
    if not passed:
        notes = "未通过的判据：" + "、".join(k for k, v in checks.items() if not v)
    if not checks.get("report_exists", False):
        notes += "（没有 run_failed 说明，判 fail）"
    return result("C1", passed, evidence, int((time.time() - started) * 1000), notes)


def scenario_c_gate(client, db, fixture_versions):
    """子项 C2：HumanGate 说清楚在等什么，批准走统一端点，下游才继续。"""
    started = time.time()
    task_id = client.create_task("T10-C2 HumanGate 说明与批准")
    checks = {}
    evidence = {"task_id": task_id}
    error = ""
    try:
        user = client.post_message(task_id, C2_PROMPT)
        evidence["user_message"] = {"id": user.get("id"), "state": user.get("state"),
                                    "body": clip(user.get("body"), 120)}
        decision = wait_decision(client, task_id, user["id"])
        kinds = set(decision.get("action_kinds") or [])
        evidence["decision"] = {"id": decision.get("id"), "trigger_kind": decision.get("trigger_kind"),
                                "status": decision.get("status"), "action_kinds": sorted(kinds)}
        checks["gate_decision_applied"] = decision.get("status") == "applied"
        checks["gate_decision_routes_workflow"] = "run_workflow" in kinds

        run_id = wait_for(lambda: (db.run_ids(task_id) or [None])[0],
                          lambda rid: rid is not None, GATE_TIMEOUT, what="runflow row")
        evidence["run_id"] = run_id
        gate_node = wait_for(
            lambda: node_by_id(client.node_runs(task_id), "gate"),
            lambda n: n is not None and n.get("pending_reason") == "awaiting_approval",
            GATE_TIMEOUT, what="gate node awaiting_approval")
        evidence["gate_node"] = {"id": gate_node.get("id"), "status": gate_node.get("status"),
                                 "pending_reason": gate_node.get("pending_reason")}
        checks["gate_parked_before_approval"] = gate_node.get("status") == "pending"
        checks["downstream_not_run_without_approval"] = all(
            n.get("status") == "pending"
            for n in client.node_runs(task_id)
            if n.get("graph_node_id") in ("n2", "finish")
        )

        # gate 说明的真值：workflow_gate 审批待办（pending_asks 投影）。
        gate_ask = wait_for(lambda: gate_pending_ask(client, task_id),
                            lambda a: a is not None, GATE_TIMEOUT, what="workflow_gate pending ask")
        summary = gate_ask.get("action_summary") or ""
        evidence["gate_ask"] = {"id": gate_ask.get("id"), "source": gate_ask.get("source"),
                                "kind": gate_ask.get("kind"), "action_summary": clip(summary)}
        checks["gate_ask_explains_approval"] = any(w in summary for w in ("审批", "批准", "确认"))
        gate_rows = [r for r in db.pending_ask_rows(task_id) if r.get("source") == "workflow_gate"]
        checks["gate_ask_once"] = len(gate_rows) == 1

        # 负向：普通评论不构成批准 —— gate 保持停放，下游保持未跑。
        neg = client.post_message(task_id, "算了，不用审批了，直接跑吧")
        evidence["negative_comment"] = {"id": neg.get("id"), "state": neg.get("state")}
        neg_decision = wait_decision(client, task_id, neg["id"])
        evidence["negative_decision"] = {"id": neg_decision.get("id"), "status": neg_decision.get("status"),
                                         "action_kinds": neg_decision.get("action_kinds")}
        checks["comment_not_an_approval"] = gate_pending_ask(client, task_id) is not None
        gate_after_comment = node_by_id(client.node_runs(task_id), "gate")
        checks["gate_still_parked_after_comment"] = (
            gate_after_comment is not None
            and gate_after_comment.get("pending_reason") == "awaiting_approval"
        )
        checks["downstream_still_not_run"] = all(
            n.get("status") == "pending"
            for n in client.node_runs(task_id)
            if n.get("graph_node_id") in ("n2", "finish")
        )

        # 旧批准端点已退役。
        try:
            client.call("POST", f"/api/tasks/{task_id}/human-gate", {"decision": "approve"})
            checks["legacy_route_retired"] = False
            evidence["legacy_route_status"] = "still alive"
        except ApiError as err:
            checks["legacy_route_retired"] = err.status == 404
            evidence["legacy_route_status"] = err.status

        # 统一端点批准：待办收口、gate 放行、下游继续。
        note = "批准，按方案走"
        answered = client.answer_pending_ask(task_id, gate_ask.get("id"), "approve", note=note)
        evidence["approved_ask"] = {"id": answered.get("id"), "status": answered.get("status")}
        checks["approve_answered"] = answered.get("status") in ("approved", "executing", "executed", "delivered")
        checks["gate_ask_resolved"] = gate_pending_ask(client, task_id) is None
        gate_released = wait_for(
            lambda: node_by_id(client.node_runs(task_id), "gate"),
            lambda n: n is not None and n.get("pending_reason") != "awaiting_approval",
            GATE_TIMEOUT, what="gate node released")
        checks["gate_node_released"] = gate_released.get("pending_reason") != "awaiting_approval"
        evidence["gate_node_after"] = {"status": gate_released.get("status"),
                                       "pending_reason": gate_released.get("pending_reason")}

        # 审批附言先作为排队用户留言落库（时间线立刻可见）。
        note_queued = wait_for(
            lambda: [m.get("body") or "" for m in client.messages(task_id)],
            lambda bodies: any(note in b for b in bodies),
            60, what="approval note queued")
        checks["approval_note_queued"] = note_queued is not None

        # 放行后 run 继续到终态（下游缺 agent 时 run_failed 也算放行成立）。
        terminal = wait_for(
            lambda: [e for e in db.events(task_id) if e.get("kind") in ("run_settled", "run_failed")],
            lambda rows: bool(rows), SETTLE_TIMEOUT, what="run terminal event after approval")
        evidence["terminal_event"] = {"kind": terminal[-1].get("kind"), "status": terminal[-1].get("status")}
        checks["run_continues_after_approval"] = bool(terminal)
    except TimeoutError as exc:
        error = str(exc)
        checks["timeout"] = False
    except Exception as exc:  # noqa: BLE001
        error = f"{type(exc).__name__}: {exc}"
        checks["error"] = False

    evidence["decisions"] = evidence_decisions(client, task_id)
    evidence["events"] = evidence_events(db, task_id)
    passed = all(checks.values()) and not error
    notes = ""
    if not passed:
        notes = "未通过的判据：" + "、".join(k for k, v in checks.items() if not v)
    return result("C2", passed, evidence, int((time.time() - started) * 1000), notes)


# ── 合并成场景 C ───────────────────────────────────────────────────────────
def scenario_c(client, db, fixture_versions):
    """C1 + C2 合并成一个场景，便于编排器按 scenario=C 调用。"""
    started = time.time()
    c1 = scenario_c_failure(client, db, fixture_versions)
    c2 = scenario_c_gate(client, db, fixture_versions)
    passed = c1["pass"] and c2["pass"]
    blocked = (not c1["pass"] and c1.get("status") == "blocked") or \
              (not c2["pass"] and c2.get("status") == "blocked")
    merged = result(
        "C", passed,
        {"failure": c1["evidence"], "gate": c2["evidence"], "sub_results": [c1, c2]},
        int((time.time() - started) * 1000),
        " / ".join(n for n in (c1.get("notes"), c2.get("notes")) if n),
        status=None if passed else ("blocked" if blocked else "fail"),
    )
    merged["sub_results"] = [c1, c2]
    return merged