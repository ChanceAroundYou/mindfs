#!/usr/bin/env python3
"""T10 验收场景 A/B：需求→执行→主动汇报、中途留言有归宿。

从 `test_task_router_coordinate.py` 拆出（500 行硬线）。这里只放场景编排，
机械部分（HTTP/只读库/取证）在 `test_task_router_coordinate_common.py`，
夹具定义在 `test_task_router_coordinate_fixtures.py`。

判据一律「有库行/有决策/有对话回合」才算通过；任何跑不起来的子项写 blocked。

G-WTQ 契约：用户留言走 POST /messages（message_queue 真值），对话历史经
/router-session/transcript 可见，汇报文本的持久公开真值是决策详情里的 say
动作正文；旧 /activities 活动行一律不再作为证据。
"""

from __future__ import annotations

import time

from test_task_router_coordinate_common import (
    DECISION_TIMEOUT,
    SETTLE_TIMEOUT,
    clip,
    evidence_decisions,
    evidence_events,
    evidence_message_queue,
    evidence_nodes,
    has_internal_id,
    nodes_all_settled,
    result,
    say_bodies,
    wait_decision,
    wait_event_decision,
    wait_event_terminal,
    wait_for,
)

A_PROMPT = (
    "帮我实现一个需求：统计本仓库里所有的 TODO 注释，按文件汇总数量，"
    "把结果写进 todos.md。用 workflow 跑，跑完回我一句结果。"
)

B_PROMPT = (
    "帮我重构 auth 模块的登录入口：拆出独立的凭证校验函数，补一个最小单测，"
    "改完跑一遍测试确认没回归。用 workflow 跑，中途我会再发一条留言，"
    "到时按我说的调整方向。"
)


def comment_home(db, task_id, comment_id):
    """send_to_node 投递给节点的那条留言落在哪（key `node:<message_id>`）。

    投递完成后删行；返回 None = 已消费或没走节点通道。
    """
    for row in db.message_queue(task_id):
        if row.get("idempotency_key") == "node:" + comment_id:
            return row
    return None


def settle_and_report(client, db, task_id, run_id):
    """等 run 落定，取结算事件、事件决策、节点与汇报取证。

    旧契约里「主动汇报」的证据是 bound_user_activity_id 的 progress 活动行；
    G-WTQ 后它的公开真值是 run_settled 决策 + 决策里的 say 动作正文。
    """
    event = wait_event_terminal(db, task_id, "run_settled", SETTLE_TIMEOUT, run_id=run_id)
    decision = wait_event_decision(client, task_id, "run_settled")
    nodes = client.node_runs(task_id)
    node_ok = nodes_all_settled(nodes) and all(n.get("status") == "success" for n in nodes)
    reports = say_bodies(client, task_id, decision.get("id"))
    replies = [text for role, _kind, text in client.transcript_texts(task_id) if role == "assistant"]
    report = {
        "decision_id": decision.get("id"),
        "status": decision.get("status"),
        "say_bodies": [clip(body, 200) for body in reports],
        "assistant_turns": len(replies),
    }
    return node_ok, nodes, event, decision, report


# ── 场景 A：需求 → 执行 → 主动汇报 ─────────────────────────────────────────
def scenario_a(client, db, fixture_versions):
    """子项 A：一条需求 → 路由执行 workflow → 跑完主动汇报一句结果。"""
    started = time.time()
    task_id = client.create_task("T10-A 需求→执行→主动汇报")
    checks = {}
    evidence = {"task_id": task_id}
    error = ""
    try:
        user = client.post_message(task_id, A_PROMPT)
        evidence["user_message"] = {"id": user.get("id"), "state": user.get("state"),
                                    "body": clip(user.get("body"), 120)}
        decision = wait_decision(client, task_id, user["id"])
        kinds = set(decision.get("action_kinds") or [])
        evidence["decision"] = {"id": decision.get("id"), "trigger_kind": decision.get("trigger_kind"),
                                "status": decision.get("status"), "action_kinds": sorted(kinds)}
        checks["message_decision_applied"] = decision.get("status") == "applied"
        checks["decision_routes_workflow"] = "run_workflow" in kinds

        if "run_workflow" in kinds:
            run_id = wait_for(lambda: (db.run_ids(task_id) or [None])[0],
                              lambda rid: rid is not None, DECISION_TIMEOUT, what="runflow row")
            evidence["run_id"] = run_id
            node_ok, nodes, event, settle, report = settle_and_report(client, db, task_id, run_id)
            evidence["nodes"] = evidence_nodes(nodes)
            evidence["settle_event"] = {"id": event.get("id"), "kind": event.get("kind"),
                                        "status": event.get("status")}
            evidence["settle_decision"] = {"id": settle.get("id"), "status": settle.get("status"),
                                           "trigger_kind": settle.get("trigger_kind")}
            evidence["report"] = report
            checks["execution_succeeded"] = node_ok
            checks["settle_event_done"] = event.get("status") == "done"
            checks["settle_decision_applied"] = settle.get("status") == "applied"
            checks["settle_decision_is_event"] = (settle.get("trigger_kind") or "").startswith("run_")
            # 「只汇报一次」的新口径：run_settled 决策只有一条，且带动作正文。
            settle_count = sum(1 for d in client.decisions(task_id)
                               if d.get("trigger_kind") == "run_settled")
            checks["report_decision_once"] = settle_count == 1
            checks["report_has_say_action"] = any(report["say_bodies"])
            checks["report_has_no_internal_id"] = not any(has_internal_id(b) for b in report["say_bodies"])
            checks["conversation_has_replies"] = report["assistant_turns"] >= 1
        else:
            # 需求明确要求执行：没走 workflow 就是契约失败（模型直接答复不算达标）。
            checks["execution_succeeded"] = False
            evidence["note"] = "router did not choose run_workflow"
    except TimeoutError as exc:
        error = str(exc)
        checks["timeout"] = False
    except Exception as exc:  # noqa: BLE001 —— 验收脚本要把任何失败落成证据
        error = f"{type(exc).__name__}: {exc}"
        checks["error"] = False

    evidence["decisions"] = evidence_decisions(client, task_id)
    evidence["events"] = evidence_events(db, task_id)
    passed = all(checks.values()) and not error
    notes = ""
    if not passed:
        notes = "未通过的判据：" + "、".join(k for k, v in checks.items() if not v)
    return result("A", passed, evidence, int((time.time() - started) * 1000), notes)


# ── 场景 B：中途留言有归宿 ─────────────────────────────────────────────────
def scenario_b(client, db, fixture_versions):
    """子项 B：执行中途再发一条留言，Router 必须给它一个归宿。"""
    started = time.time()
    task_id = client.create_task("T10-B 中途留言有归宿")
    checks = {}
    evidence = {"task_id": task_id}
    error = ""
    try:
        user = client.post_message(task_id, B_PROMPT)
        wait_decision(client, task_id, user["id"])
        run_id = wait_for(lambda: (db.run_ids(task_id) or [None])[0],
                          lambda rid: rid is not None, DECISION_TIMEOUT, what="runflow row")
        evidence["run_id"] = run_id

        body2 = "先不用管那个问题，把 n2 的产物路径贴出来就行。"
        user2 = client.post_message(task_id, body2)
        evidence["user_message2"] = {"id": user2.get("id"), "state": user2.get("state"),
                                     "body": clip(user2.get("body"), 120)}
        decision2 = wait_decision(client, task_id, user2["id"])
        kinds2 = set(decision2.get("action_kinds") or [])
        evidence["decision2"] = {"id": decision2.get("id"), "status": decision2.get("status"),
                                 "trigger_kind": decision2.get("trigger_kind"),
                                 "action_kinds": sorted(kinds2),
                                 "error": clip(decision2.get("error") or "")}
        checks["delivered_decision_applied"] = decision2.get("status") == "applied"

        # D-1 回归：任何派发路径都不得再因「agent required」失败。
        checks["no_agent_required_regression"] = "agent required" not in (decision2.get("error") or "")

        # 留言在对话面有身份：转录里出现 kind=user_message 的回合。
        turns = client.transcript_texts(task_id)
        user_turns = [text for role, kind, text in turns if role == "user" and kind == "user_message"]
        evidence["user_turns"] = len(user_turns)
        checks["message_visible_in_conversation"] = any(body2[:20] in text for text in user_turns)

        # 归宿三选一：节点通道落过库（send_to_node）、被决策消费、对话面可见。
        home = comment_home(db, task_id, user2["id"])
        evidence["comment_home"] = home
        evidence["comment_queue"] = evidence_message_queue(db, task_id)
        queued_ids = {m.get("id") for m in client.messages(task_id)}
        consumed = user2["id"] not in queued_ids
        assistant_after = sum(1 for role, _k, _t in turns if role == "assistant")
        checks["comment_has_home"] = home is not None or consumed or assistant_after >= 1
        checks["no_silent_disappearance"] = (
            decision2.get("status") == "applied"
            and (consumed or home is not None or assistant_after >= 1)
        )
        evidence["nodes"] = evidence_nodes(client.node_runs(task_id))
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
    if checks.get("no_agent_required_regression") is False:
        notes += "（D-1 回归：派发出现 agent required → 直接 BLOCKED）"
        return result("B", False, evidence, int((time.time() - started) * 1000), notes, status="blocked")
    return result("B", passed, evidence, int((time.time() - started) * 1000), notes)