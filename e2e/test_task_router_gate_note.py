#!/usr/bin/env python3
"""G-MY 隔离验收：审批待办说清在批什么、审批附言驱动下一轮、末端 gate 不再卡人。

用法（只在隔离实例上跑，绝不指向线上 7331）：

    python3 e2e/test_task_router_gate_note.py \
        --base http://127.0.0.1:7435/mindfs \
        --user <隔离账户 id> --root <隔离 root> \
        --iso-root <隔离根目录> --workflows <隔离根>/config/workflows.json \
        --out <证据 json 路径>

场景（--scenarios A,B,C，默认全跑）：
  A. 审批待办自述：跑到 human_gate 必须物化 workflow_gate 审批待办，摘要带上
     gate 提示；上游产出与 gate 停放状态可见（G-WTQ 后卡片正文 = pending ask 的
     action_summary，旧 human_gate 活动卡已退役）。
  B. 审批附言驱动下一轮：统一作答端点带 note 批准 → gate 放行、附言作为排队
     用户留言立刻可见、这一轮成功收尾后附言交给 Router 形成新一轮决策。
  C. 末端 gate 不再卡人：定义期拒绝（400）+ 旧版本运行期自动通过、不物化待办。

G-WTQ 契约（2026-12-22）：审批真值是 pending_asks（source=workflow_gate、
kind=approval，`ensureWorkflowGatePendingAsk` 已接线），批准/附言走统一作答端点
`POST /pending-asks/{askId}/answer`；旧 `/human-gate` 端点只断言 404；
活动行（human_gate 卡、回执）一律不再作为证据。

判据（任一不成立即失败）：
  A. 待办物化且 kind/source 正确；action_summary 含 gate 提示；上游节点产出可读；
     gate 节点停在 pending + awaiting_approval。
  B. 批准前 gate 停放、下游不跑、旧端点 404 无副作用；批准后待办收口、附言立刻
     排队可见、gate 放行、这一轮收尾后附言驱动出 trigger_kind=user_message 的
     新决策。
  C. 末端 gate 定义被拒；旧版本运行时节点 success 且不物化 workflow_gate 待办。

已知缺口（如实记录，不当作通过）：
  - 审批附言的 feishu 侧等价路径不在 e2e 覆盖内；HTTP 统一端点路径已可驱动。
  - 场景 B/C 需要真实 agent 才能跑到 gate / 收尾（夹具节点是 agent kind）。
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
import traceback
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_task_router_coordinate_common import (  # noqa: E402
    ApiError,
    Client,
    clip,
    gate_pending_ask,
    is_model_unavailable,
    node_by_id,
    wait_for,
)

ONLINE_PORT = 7331
EXEC_TIMEOUT = 300
SETTLE_TIMEOUT = 300

SCENARIO_NAMES = {
    "A": "审批待办自述",
    "B": "审批附言驱动下一轮",
    "C": "末端 gate 不再卡人",
}

QUIET_PROMPT = "这一轮只输出一行文字：{line}。不要改动任何文件。"
AGENT_PROFILE = {"agent": "claude", "model": "sonnet"}


def online_health(port=ONLINE_PORT):
    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/mindfs/health", timeout=5) as resp:
            return resp.status
    except urllib.error.HTTPError as err:
        return err.code
    except (urllib.error.URLError, OSError):
        return 0


def result(key, ok, evidence, latency_ms, error=""):
    return {"pass": bool(ok), "status": "pass" if ok else "fail",
            "evidence": evidence, "error": clip(error, 500), "latency_ms": latency_ms}


def gate_asks(client, task_id):
    """任务当前挂着的 workflow_gate 审批待办（pending_asks 投影）。"""
    return [a for a in client.pending_asks(task_id)
            if a.get("source") == "workflow_gate" and a.get("kind") == "approval"]


def waiting_gate_ask(client, task_id, timeout=EXEC_TIMEOUT):
    """等一个 workflow_gate 审批待办物化（运行到 gate 需要真实 agent 回合）。"""
    return wait_for(lambda: (gate_asks(client, task_id) or [None])[0],
                    lambda a: a is not None, timeout, what="a workflow_gate pending ask")


def node_statuses(client, task_id):
    """唯一 Node 模型（G-WTQ）：JSON 键是 graph_node_id，没有 attempt 维度。"""
    return {r.get("graph_node_id"): r.get("status") for r in client.node_runs(task_id)}


def node_output(node):
    return clip(json.dumps((node or {}).get("output") or {}, ensure_ascii=False), 240)


def scenario_a(client, fixtures):
    """审批待办必须自述：只在待办物化后才判定。"""
    started = time.time()
    task_id = client.create_task("G-MY-A 审批待办自述")
    client.post_message(task_id, "跑一遍需要审批的流程，跑到审批那一步停下。",
                        choice="specified", version_id=fixtures["gmy-gate"])
    ask = waiting_gate_ask(client, task_id)
    summary = ask.get("action_summary") or ""
    nodes = client.node_runs(task_id)
    prepare = node_by_id(nodes, "prepare")
    gate = node_by_id(nodes, "gate")
    evidence = {
        "task_id": task_id,
        "ask": {"id": ask.get("id"), "source": ask.get("source"), "kind": ask.get("kind"),
                "action_summary": clip(summary)},
        "prepare_output": node_output(prepare),
        "gate_node": {"id": (gate or {}).get("id"), "status": (gate or {}).get("status"),
                      "pending_reason": (gate or {}).get("pending_reason")},
        "node_statuses": node_statuses(client, task_id),
    }
    problems = []
    if ask.get("source") != "workflow_gate" or ask.get("kind") != "approval":
        problems.append(f"审批待办不是 workflow_gate approval：{ask}")
    if "上面的准备结果可以继续吗" not in summary:
        problems.append(f"审批待办摘要没有带上 gate 提示：{summary}")
    if not prepare or prepare.get("status") != "success" or not node_output(prepare).strip():
        problems.append(f"上游 prepare 节点没有可读产出：{prepare}")
    if not gate or gate.get("status") != "pending" or gate.get("pending_reason") != "awaiting_approval":
        problems.append(f"gate 节点没有停在 pending+awaiting_approval：{gate}")
    return result("A", not problems, evidence, int((time.time() - started) * 1000), "；".join(problems))


def scenario_b(client, fixtures):
    """审批附言驱动下一轮：统一端点带 note 批准，附言排队→收尾派发→新一轮。

    G-WTQ 后带附言批准的存活入口是统一作答端点
    `POST /api/tasks/{id}/pending-asks/{askId}/answer`（action=approve + note）。
    附言经 ResolveWorkflowHumanGate 先作为排队用户留言落库（时间线立刻可见），
    这一轮成功收尾后 dispatchQueuedGateNote 把它交给 Router 形成新一轮决策。
    旧 POST /api/tasks/{id}/human-gate 已退役，只断言 404 且无副作用。
    """
    started = time.time()
    note = "批准。另外请顺手确认收尾节点确实执行了。"
    task_id = client.create_task("G-MY-B 审批附言驱动下一轮")
    client.post_message(task_id, "跑一遍需要审批的流程，等我批准。",
                        choice="specified", version_id=fixtures["gmy-gate"])
    ask = waiting_gate_ask(client, task_id)
    node = wait_for(
        lambda: node_by_id(client.node_runs(task_id), "gate"),
        lambda n: n is not None and n.get("status") == "pending"
        and n.get("pending_reason") == "awaiting_approval",
        EXEC_TIMEOUT,
        what="gate node parked pending+awaiting_approval",
    )
    finish = node_by_id(client.node_runs(task_id), "finish")
    problems = []
    if not finish or finish.get("status") != "pending":
        problems.append(f"gate 停住时下游 finish 节点不应进执行：{finish}")

    # 旧审批端点已退役：404（路由随统一 PendingAsk 下线）。
    legacy_status = None
    try:
        legacy_status, _ = client.call(
            "POST",
            f"/api/tasks/{task_id}/human-gate",
            {"decision": "approve", "note": note},
        )
        problems.append(f"旧 human-gate 审批端点应已退役（404），实际 {legacy_status}")
    except ApiError as err:
        legacy_status = err.status
        if err.status != 404:
            problems.append(f"旧审批端点应返回 404，实际 {err.status}：{err}")

    # 404 不产生副作用：gate 仍停住、任务不被取消。
    after = node_by_id(client.node_runs(task_id), "gate")
    if not after or after.get("status") != "pending" or after.get("pending_reason") != "awaiting_approval":
        problems.append(f"404 不应改变 gate 节点停住状态：{after}")
    task_status = client.task(task_id).get("status")
    if task_status not in ("pending", "running"):
        problems.append(f"任务不应被 404 结算：status={task_status}")

    # 统一端点带附言批准。
    answered = client.answer_pending_ask(task_id, ask.get("id"), "approve", note=note)
    if answered.get("status") not in ("approved", "executing", "executed", "delivered"):
        problems.append(f"批准作答后待办状态异常：{answered.get('status')}")
    if gate_pending_ask(client, task_id) is not None:
        problems.append("批准后 workflow_gate 待办没有收口")

    # 附言先作为排队用户留言落库（时间线立刻可见）。
    note_queued = wait_for(
        lambda: [m.get("body") or "" for m in client.messages(task_id)],
        lambda bodies: any(note in b for b in bodies),
        60,
        what="approval note queued as user message",
    )
    if note_queued is None:
        problems.append("审批附言没有作为排队用户留言出现：用户看不到附言已收下")

    # gate 放行：节点离开 awaiting_approval，finish 真的跑了。
    released = wait_for(
        lambda: node_by_id(client.node_runs(task_id), "gate"),
        lambda n: n is not None and n.get("pending_reason") != "awaiting_approval",
        EXEC_TIMEOUT,
        what="gate node released",
    )
    settled = wait_for(
        lambda: node_statuses(client, task_id),
        lambda s: s.get("finish") in ("success", "fail", "cancelled"),
        EXEC_TIMEOUT,
        what="finish node to settle",
    )
    if settled.get("finish") != "success":
        problems.append(f"批准后 finish 节点没有成功：{settled}")

    # 这一轮成功收尾后，附言交给 Router：出现 user_message 触发的小决策。
    # 初始留言是 specified（不进 Router），所以这条决策只能来自附言派发。
    note_decision = wait_for(
        lambda: [d for d in client.decisions(task_id) if d.get("trigger_kind") == "user_message"],
        lambda rows: bool(rows),
        SETTLE_TIMEOUT,
        what="note-driven user_message decision",
    )
    if not note_decision:
        problems.append("附言没有驱动出新一轮 Router 决策：dispatchQueuedGateNote 未生效")

    evidence = {
        "task_id": task_id,
        "ask": {"id": ask.get("id"), "action_summary": clip(ask.get("action_summary") or "")},
        "answered_ask": {"id": answered.get("id"), "status": answered.get("status")},
        "gate_node": {"id": node.get("id"), "status": node.get("status"),
                      "pending_reason": node.get("pending_reason")},
        "gate_node_after": {"status": released.get("status"),
                            "pending_reason": released.get("pending_reason")},
        "note_queued": note_queued,
        "node_statuses": settled,
        "note_decision": {"id": (note_decision or [{}])[0].get("id"),
                          "status": (note_decision or [{}])[0].get("status")},
        "legacy_endpoint_status": legacy_status,
        "task_status": task_status,
    }
    return result("B", not problems, evidence, int((time.time() - started) * 1000), "；".join(problems))


def scenario_c(client, workflows_path, fixtures):
    """末端 gate：定义期拒绝（HTTP 400）+ 旧版本运行期自动通过。"""
    started = time.time()
    evidence = {}
    problems = []

    # C1 定义期：建一个末端 gate 的 workflow 必须被拒。
    wid = "gmy-terminal"
    client.try_call("DELETE", f"/api/workflows/{wid}")
    try:
        client.call("POST", "/api/workflows", {
            "workflow_id": wid, "root_id": client.root, "author": "gmy",
            "graph": {"nodes": [{"id": "verify", "name": "验收", "kind": "human_gate",
                                 "params": {"prompt": "验收"}}], "edges": []},
        })
        problems.append("末端 human_gate 的定义被接受了：应当 400 拒绝")
        evidence["authoring"] = "accepted"
    except ApiError as err:
        evidence["authoring"] = {"status": err.status, "body": clip(err.body or "", 300)}
        if err.status != 400:
            problems.append(f"末端 gate 拒绝状态码 = {err.status}，期望 400")

    # C2 旧版本：直接往隔离实例的 workflows.json 塞一个末端 gate 的已发布版本
    # （模拟 workflow-new-feature:v1），再用 workflow_choice=specified 建 Run。
    version_id, inject_note = inject_legacy_terminal_version(workflows_path, "gmy-legacy-terminal")
    evidence["legacy_version"] = {"id": version_id, **inject_note}
    if version_id:
        task_id = client.create_task("G-MY-C 旧版本末端 gate")
        client.post_message(task_id, "跑一遍旧版本的末端审批流程。",
                            choice="specified", version_id=version_id)
        try:
            statuses = wait_for(
                lambda: node_statuses(client, task_id),
                lambda s: s.get("verify") in ("success", "fail", "cancelled"),
                EXEC_TIMEOUT,
                what="legacy terminal gate to settle",
            )
            evidence["node_statuses"] = statuses
            if statuses.get("verify") != "success":
                problems.append(f"旧版本末端 gate 状态 = {statuses.get('verify')}，期望 success（自动通过）")
        except TimeoutError:
            evidence["node_statuses"] = node_statuses(client, task_id)
            problems.append("旧版本末端 gate 一直没结算：它仍然卡住了用户")
        waiting = gate_asks(client, task_id)
        evidence["waiting_asks"] = len(waiting)
        if waiting:
            problems.append("旧版本末端 gate 仍然物化了审批待办：用户会被要求批一个没有下游的东西")
        gate_runs = [r for r in client.node_runs(task_id) if r.get("graph_node_id") == "verify"]
        evidence["gate_node_runs"] = [{"status": r.get("status"), "output": r.get("output")} for r in gate_runs]

    return result("C", not problems, evidence, int((time.time() - started) * 1000), "；".join(problems))


def inject_legacy_terminal_version(path, workflow_id):
    """把末端 gate 的已发布版本写进隔离实例的 workflows.json（只动隔离根）。

    不能走 HTTP：定义期校验正是要拒绝这种图。旧版本能建 Run 是运行期兼容，
    所以这里直接构造与 PublishDraft 相同形状的版本记录。
    """
    if not path:
        return "", {"skipped": "no workflows.json path"}
    try:
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError) as err:
        return "", {"error": f"read {path}: {err}"}
    versions = data.setdefault("versions", {})
    seqs = data.setdefault("next_seq", {})
    seq = int(seqs.get(workflow_id, 1) or 1)
    version_id = f"{workflow_id}:v{seq}"
    versions[version_id] = {
        "version": version_id,
        "workflow_id": workflow_id,
        "revision": "r1",
        "graph": {
            "nodes": [
                {"id": "prepare", "name": "准备", "kind": "agent",
                 "params": {**AGENT_PROFILE, "prompt": QUIET_PROMPT.format(line="准备完成。")}},
                {"id": "verify", "name": "验收", "kind": "human_gate", "params": {"prompt": "验收"}},
            ],
            "edges": [{"from": "prepare", "to": "verify"}],
        },
        "author": "gmy",
        "published_by": "gmy",
        "published_at": "2026-11-19T00:00:00Z",
    }
    seqs[workflow_id] = seq + 1
    meta = data.setdefault("meta", {})
    meta[workflow_id] = {"id": workflow_id, "name": "G-MY 旧版本末端审批", "description": "旧版本的末端 gate",
                         "use_cases": [], "tags": [], "auto_select_enabled": False}
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(data, fh, ensure_ascii=False, indent=2)
    os.replace(tmp, path)
    return version_id, {"path": path}


def ensure_fixtures(client):
    """gate 有下游：定义期合法（末端 gate 现在会被拒，所以身后必须还有节点）。"""
    nodes = [
        {"id": "prepare", "name": "准备", "kind": "agent",
         "params": {**AGENT_PROFILE, "prompt": QUIET_PROMPT.format(line="准备完成：已整理好待审批的内容。")}},
        {"id": "gate", "name": "确认继续", "kind": "human_gate", "params": {"prompt": "上面的准备结果可以继续吗？"}},
        {"id": "finish", "name": "收尾", "kind": "agent",
         "params": {**AGENT_PROFILE, "prompt": QUIET_PROMPT.format(line="收尾完成。")}},
    ]
    edges = [{"from": "prepare", "to": "gate"}, {"from": "gate", "to": "finish"}]
    return {"gmy-gate": client.ensure_fixture("gmy-gate", "G-MY 审批夹具", "准备 → 审批 → 收尾", nodes, edges)}


def main(argv=None):
    parser = argparse.ArgumentParser(description="G-MY 隔离验收：审批待办 / 附言 / 末端 gate")
    parser.add_argument("--base", required=True)
    parser.add_argument("--user", required=True)
    parser.add_argument("--root", required=True)
    parser.add_argument("--iso-root", default="",
                        help="隔离根（--workflows 必须落在它里面才会写入）")
    parser.add_argument("--workflows", default="",
                        help="隔离实例的 workflows.json（场景 C 注入旧版本用；必须落在隔离根内）")
    parser.add_argument("--out", default="")
    parser.add_argument("--scenarios", default="A,B,C")
    args = parser.parse_args(argv)
    scenarios = [s.strip().upper() for s in args.scenarios.split(",") if s.strip()]
    unknown = [s for s in scenarios if s not in SCENARIO_NAMES]
    if unknown:
        raise SystemExit(f"未知场景 {unknown}（可选 A,B,C）")
    if f":{ONLINE_PORT}" in args.base:
        print(f"拒绝：不得指向线上 {ONLINE_PORT}", file=sys.stderr)
        return 2

    client = Client(args.base, args.user, args.root)
    if args.workflows and not os.path.abspath(args.workflows).startswith(os.path.abspath(args.iso_root) + os.sep):
        print(f"拒绝：--workflows 必须落在 --iso-root 内：{args.workflows}", file=sys.stderr)
        return 2

    health_before = online_health()
    try:
        fixtures = ensure_fixtures(client)
    except ApiError as err:
        print(f"夹具创建失败：{err}", file=sys.stderr)
        return 2
    print(f"fixtures={fixtures}", flush=True)

    runners = {
        "A": lambda: scenario_a(client, fixtures),
        "B": lambda: scenario_b(client, fixtures),
        "C": lambda: scenario_c(client, args.workflows, fixtures),
    }
    results = []
    for key in scenarios:
        started = time.time()
        print(f"→ [{key}] {SCENARIO_NAMES[key]} 开始", flush=True)
        try:
            entry = runners[key]()
        except (ApiError, TimeoutError, KeyboardInterrupt) as err:
            entry = result(key, False, {"error": clip(str(err), 800),
                                        "traceback": clip(traceback.format_exc(), 1200)},
                           int((time.time() - started) * 1000), "场景执行异常")
        except Exception as err:  # noqa: BLE001  验收脚本把任何异常变成显式失败
            entry = result(key, False, {"error": clip(repr(err), 800),
                                        "traceback": clip(traceback.format_exc(), 1200)},
                           int((time.time() - started) * 1000), "脚本异常，非产品判定")
        entry.update({"scenario": key, "name": SCENARIO_NAMES[key]})
        results.append(entry)
        print(f"← [{key}] {entry['status']} ({entry['latency_ms']}ms)"
              + (f"  {entry['error']}" if entry.get("error") else ""), flush=True)

    health_after = online_health()
    payload = {
        "base": args.base, "root": args.root,
        "router_status": client.router_status(),
        "online_health": {"before": health_before, "after": health_after},
        "scenarios": results,
        "summary": {"total": len(results), "passed": sum(1 for r in results if r["pass"]),
                    "failed": sum(1 for r in results if not r["pass"])},
    }
    if args.out:
        with open(args.out, "w", encoding="utf-8") as fh:
            json.dump(payload, fh, ensure_ascii=False, indent=2)
        print(f"结果已写入 {args.out}", flush=True)
    else:
        print(json.dumps(payload, ensure_ascii=False, indent=2))

    if health_before != 200 or health_after != 200:
        print(f"警告：线上 health before={health_before} after={health_after}", file=sys.stderr)
    errors = " ".join(str(r.get("error") or "") for r in results)
    if results and all(not r["pass"] for r in results) and is_model_unavailable(errors):
        return 2
    return 0 if all(r["pass"] for r in results) else 1


if __name__ == "__main__":
    sys.exit(main())