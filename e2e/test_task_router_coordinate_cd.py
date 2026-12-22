#!/usr/bin/env python3
"""T10 验收场景 D：隔离进程重启对账。

从 `test_task_router_coordinate_scenarios.py` 再拆一层（500 行硬线）。场景 D 只动
`--iso-root` 自己的 pid/端口，并且每次停/起都核对线上 7331 的 health。

G-WTQ 契约：对账快照取 message_queue / router_decisions / router_events / runflows；
「主动汇报只一次」的真值是 run_settled/run_failed 决策唯一，不再有活动行。
"""

from __future__ import annotations

import os
import subprocess
import time

from test_task_router_coordinate_common import (
    clip,
    evidence_events,
    evidence_nodes,
    result,
    wait_decision,
    wait_for,
)

EXEC_TIMEOUT = 300
GATE_TIMEOUT = 240
SETTLE_TIMEOUT = 300
RESTART_CONVERGE_TIMEOUT = 180
TERMINAL_EVENT = {"done", "failed", "skipped"}
REPORT_KINDS = ("run_settled", "run_failed")


# ── 场景 D：隔离进程重启对账 ───────────────────────────────────────────────


def iso_env(root, port):
    env = dict(os.environ)
    env.pop("ANTHROPIC_BASE_URL", None)
    env["MINDFS_ISO_ROOT"] = root
    env["MINDFS_ISO_PORT"] = str(port)
    env["MINDFS_ISO_KEEP"] = "1"
    return env


def iso_ctl(repo, root, port, action, timeout=900):
    """只动隔离根自己的 pid/端口。stdout/stderr 一并返回，写进证据。"""
    proc = subprocess.run(
        ["bash", os.path.join(repo, "scripts", "mindfs-iso.sh"), action],
        cwd=repo,
        env=iso_env(root, port),
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    return {
        "action": action,
        "returncode": proc.returncode,
        "stdout_tail": clip("\n".join((proc.stdout or "").strip().splitlines()[-14:]), 1200),
        "stderr_tail": clip("\n".join((proc.stderr or "").strip().splitlines()[-10:]), 800),
    }


def snapshot_task(db, task_id):
    return {
        "run_ids": db.run_ids(task_id),
        "message_ids": db.message_ids(task_id),
        "decision_ids": db.decision_ids(task_id),
        "events": db.events(task_id),
    }


def scenario_d(client, db, fixture_versions, iso_root, iso_port, repo):
    """重启前抓 pending/claimed 窗口，重启后断言全部收敛且无重复汇报。"""
    started = time.time()
    task_id = client.create_task("T10-D 重启对账")
    body = "请执行快速验证流程，跑完回我一句结果。"
    user = client.post_message(task_id, body)
    decision = wait_decision(client, task_id, user["id"])
    evidence = {
        "task_id": task_id,
        "request": {"body": body, "workflow_choice": "empty"},
        "first_decision": {"id": decision.get("id"), "status": decision.get("status"),
                           "action_kinds": decision.get("action_kinds")},
        "fixture_versions": fixture_versions,
        "iso_root": iso_root,
        "iso_port": iso_port,
        "online_health_before": client.health(),
    }
    if not iso_root:
        evidence["node_runs"] = evidence_nodes(client.node_runs(task_id))
        return result("D", False, evidence, int((time.time() - started) * 1000),
                      "没有 --iso-root：脚本不会自行重启实例，重启子项 blocked（其余子项由报告说明）。",
                      status="blocked")
    run_id = ""
    window = []
    try:
        run_id = wait_for(
            lambda: [n.get("runflow_id") for n in client.node_runs(task_id) if n.get("runflow_id")],
            lambda ids: bool(ids), EXEC_TIMEOUT, what="workflow run created", interval=1.0,
        )[0]
        # 盯住结算瞬间：Run 投影一进终态，事件行一出现就立刻抓窗口。
        # 0.2s 采样：事件行由结算钩子写入，而消费只在 30s 一拍的 tick 里发生，
        # 所以 pending/claimed 窗口最长约 30s；采到就立刻停进程。
        wait_for(
            lambda: [e for e in db.events(task_id) if e.get("run_id") == run_id
                     and e.get("kind") in ("run_settled", "run_failed")],
            lambda rows: bool(rows), EXEC_TIMEOUT, what="settle event row appears", interval=0.2,
        )
        window = db.events(task_id)
    except TimeoutError as err:
        evidence["error"] = clip(str(err), 400)
        evidence["node_runs"] = evidence_nodes(client.node_runs(task_id))
        evidence["events"] = evidence_events(db, task_id)
        return result("D", False, evidence, int((time.time() - started) * 1000),
                      "没能等到结算事件行出现，重启窗口未取得。", status="blocked")
    pending = [e for e in window if e.get("status") in ("pending", "claimed")]
    before = snapshot_task(db, task_id)
    evidence["snapshot_before_restart"] = {
        "run_count": len(before["run_ids"]),
        "message_count": len(before["message_ids"]),
        "decision_count": len(before["decision_ids"]),
        "events": evidence_events(db, task_id),
        "pending_or_claimed": [
            {"id": e.get("id"), "kind": e.get("kind"), "status": e.get("status")} for e in pending
        ],
        "run_id": run_id,
    }
    stop = iso_ctl(repo, iso_root, iso_port, "stop")
    start = iso_ctl(repo, iso_root, iso_port, "start")
    evidence["restart"] = {"stop": stop, "start": start}
    # 重启后等事件全部收敛（有界）。
    converged = None
    deadline = time.time() + RESTART_CONVERGE_TIMEOUT
    while time.time() < deadline:
        try:
            rows = db.events(task_id)
        except Exception:  # noqa: BLE001  库在重启瞬间可能短暂不可读
            rows = []
        if rows and all(e.get("status") in TERMINAL_EVENT for e in rows):
            converged = rows
            break
        time.sleep(2.0)
    after = snapshot_task(db, task_id)
    event_ids = [e.get("id") for e in after["events"]]
    # 汇报决策：重启对账不得把同一次结算汇报做成两条。
    report_decisions = [d for d in client.decisions(task_id) if d.get("trigger_kind") in REPORT_KINDS]
    report_ids = [d.get("id") for d in report_decisions]
    added_messages = sorted(set(after["message_ids"]) - set(before["message_ids"]))
    added_decisions = sorted(set(after["decision_ids"]) - set(before["decision_ids"]))
    evidence["snapshot_after_restart"] = {
        "run_count": len(after["run_ids"]),
        "message_count": len(after["message_ids"]),
        "decision_count": len(after["decision_ids"]),
        "events": evidence_events(db, task_id),
        "report_decision_count": len(report_decisions),
        "report_decisions": [
            {"id": d.get("id"), "trigger_kind": d.get("trigger_kind"), "status": d.get("status"),
             "action_kinds": d.get("action_kinds")}
            for d in report_decisions
        ],
        "added_message_ids": added_messages,
        "added_decision_ids": added_decisions,
        "online_health_after": client.health(),
        "router_status": client.router_status(),
    }
    checks = {
        "caught_pending_window": bool(pending),
        "events_all_terminal_after_restart": bool(converged) and all(
            e.get("status") in TERMINAL_EVENT for e in after["events"]
        ),
        "no_duplicate_event_rows": len(event_ids) == len(set(event_ids)),
        "no_new_run": len(after["run_ids"]) == len(before["run_ids"]),
        "report_decision_once": len(report_decisions) == 1 and len(report_ids) == len(set(report_ids)),
        "no_new_message_rows": not added_messages,
        "online_health_200_after": client.health() == 200,
    }
    evidence["checks"] = checks
    passed = all(checks.values())
    notes = "" if passed else "未通过的判据：" + "、".join(k for k, v in checks.items() if not v)
    if not pending:
        notes += "（未能在消费前停下：事件已被 30s 循环消费，重启恢复部分如实记 blocked）"
        return result("D", False, evidence, int((time.time() - started) * 1000), notes, status="blocked")
    return result("D", passed, evidence, int((time.time() - started) * 1000), notes)