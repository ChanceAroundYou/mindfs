#!/usr/bin/env python3
"""G-MT 隔离验收：用户答复真正落进停住的 Agent 节点（Router `answer_ask` → 原地重开）。

跑法（隔离实例必须先起好，端口绝不能是线上 7331）：

    python3 e2e/test_task_router_answer.py \
        --base http://127.0.0.1:7434/mindfs \
        --user u_xxxxxxxxxxxx \
        --root /tmp/mindfs-answer-iso/proj \
        --db /tmp/mindfs-answer-iso/config/mindfs/users/u_xxx/meta/proj/tasks/mindfs-tasks.db

`--db` 可选：给了就额外核对事件账本（`runflow_events`）与 `execution_gen`，没给只按 HTTP 证据判。

G-WTQ 契约下的断言链路（活动流已退役，留言/对话/账本是真值），任一不成立即失败：

1. 夹具节点先停成 `status=pending` + `pending_reason=awaiting_answer`（Run 投影
   `node_states` 对齐到 pending；`waiting_user` 节点态已退役）；
2. 用户答复那一轮的 Router 决策就是 `answer_ask`，且已 `applied`；
3. 动作里钉住的目标 `node_run_id` 就是那条停住的行；
4. **同一行原地重开**（不再有 attempt+1 新行 / `prev_attempt_id`）：行 ID 不变、
   复用同一 SessionKey、`input.user_answer` 带答复正文；`execution_gen` +1 只在
   DB（HTTP 不暴露），给了 `--db` 时核对；
5. 该行带着答复重跑并成功，节点输出里出现用户选择的方案（答复真的进了 prompt）；
6. 用户答复在对话面可见：Router 会话转录里有 kind=user_message 的回合含答复原话
   （旧契约的「已把你的答复交给…」回执活动行已退役，不再作为证据）；
7. 账本（给了 `--db` 时）：`node_retried` 事件的 payload 对得上
   （reason=user_answer、answer_activity_id=留言 ID、answer_excerpt）；
8. 任务状态落在现役词表（pending/running/success/cancelled）：成功轮次待验收停
   `pending`，任务级 `waiting_user`/`paused` 已随 G-WTQ 退役。

边界：纯标准库；`DB` 只以 `mode=ro` 打开 SQLite；不碰生产实例。
"""

from __future__ import annotations

import argparse
import json
import sys
import time
import urllib.parse

from test_task_router_coordinate_common import (
    Client,
    DB,
    clip,
    node_by_id,
    wait_decision,
    wait_for,
)

WORKFLOW_ID = "gmt-answer"
NODE_ID = "run"
ANSWER = "我希望是A"
CHOICE_MARK = "已按用户答复采用方案A"

NODE_PROMPT = (
    "这是 G-MT 隔离验收夹具。不要读取任何文件、不要调用任何工具、不要修改任何东西。\n"
    "你的任务只有一件：确认最终采用方案 A 还是方案 B。\n"
    "- 如果这段提示后面带有「## 用户答复」一节：直接采用用户答复里说的方案，"
    "用一句话中文回答「已按用户答复采用方案A。」或「已按用户答复采用方案B。」。\n"
    "- 如果没有「## 用户答复」：不要自己决定，直接回答「无法完成：需要用户确认选 A 还是 B。」。"
)


def runflow(client, task_id):
    path = f"/api/tasks/{task_id}/runflow?root_id={urllib.parse.quote(client.root)}"
    _, resp = client.call("GET", path)
    return resp.get("run") or {}


def fixture_nodes():
    return [
        {
            "id": NODE_ID,
            "name": "方案确认",
            "kind": "agent",
            "params": {
                "agent": "claude",
                "model": "sonnet",
                "effort": "low",
                "prompt": NODE_PROMPT,
            },
        }
    ]


def check(checks, name, ok, detail):
    checks.append({"check": name, "ok": bool(ok), "detail": clip(str(detail), 500)})
    return bool(ok)


def output_text(node_run):
    return json.dumps(node_run.get("output") or {}, ensure_ascii=False)


def run_scenario(client, db, log):
    checks = []
    client_router = client.router_status()
    log(f"[router] mode={client_router.get('mode')} agent={client_router.get('agent')} "
        f"model={client_router.get('model')}")

    version = client.ensure_fixture(
        WORKFLOW_ID,
        "G-MT 答复回填",
        "验收流程：节点停在 awaiting_answer，用户答复后原地重开带着答复重跑",
        fixture_nodes(),
        [],
    )
    log(f"[fixture] {WORKFLOW_ID} version={version}")

    task_id = client.create_task("gmt-answer")
    log(f"[task] {task_id}")

    # ① 用 specified 直接把流程跑起来（绕开 Router，保证首个回合是确定性的）。
    client.post_message(task_id, "请确认采用方案 A 还是方案 B。", choice="specified", version_id=version)

    # G-WTQ 唯一 Node 模型：节点停住 = status=pending + pending_reason=awaiting_answer
    # （waiting_user 节点态已退役，等待事实只在 pending_reason 上表达）。
    def parked():
        return node_by_id(client.node_runs(task_id), NODE_ID)

    first = wait_for(
        parked,
        lambda n: n is not None and n.get("status") == "pending"
        and n.get("pending_reason") == "awaiting_answer",
        300,
        what="node parks awaiting_answer",
    )
    gen_before = None
    if db is not None:
        gen_rows = db.query("SELECT execution_gen FROM runflow_nodes WHERE id = ?", (first["id"],))
        gen_before = gen_rows[0]["execution_gen"] if gen_rows else None
    run = runflow(client, task_id)
    check(checks, "1. 节点停成 pending + awaiting_answer（行状态 + Run 投影对齐）",
          first.get("status") == "pending"
          and first.get("pending_reason") == "awaiting_answer"
          and (run.get("node_states") or {}).get(NODE_ID) == "pending",
          f"node_run={first['id']} state={first.get('status')}/{first.get('pending_reason')} "
          f"node_states={run.get('node_states')}")
    check(checks, "1b. 停住原因可读（节点自报 blocked 并说明为什么需要用户）",
          (first.get("output") or {}).get("outcome") == "blocked"
          and bool(str((first.get("output") or {}).get("reason") or "").strip()),
          f"output={clip(output_text(first), 300)}")
    log(f"[parked] node_run={first['id']} execution_gen={gen_before} "
        f"session={first.get('session_key')}")

    # ② 用户回复 → Router 决策。空 workflow_choice 才会进 Router。
    user_act = client.post_message(task_id, ANSWER, choice="empty")
    log(f"[answer] message={user_act['id']} body={ANSWER}")
    decision = wait_decision(client, task_id, user_act["id"])
    kinds = decision.get("action_kinds") or []
    check(checks, "2. 决策动作是 answer_ask 且 applied",
          "answer_ask" in kinds and decision.get("status") == "applied",
          f"status={decision.get('status')} kinds={kinds} error={clip(decision.get('error') or '', 200)}")

    detail = client.decision_detail(task_id, decision["id"])
    actions = detail.get("actions") or []
    target = next((a for a in actions if a.get("kind") == "answer_ask"), {})
    check(checks, "3. 动作钉住的目标就是那条停住的行",
          target.get("node_run_id") == first["id"],
          f"target node_run_id={target.get('node_run_id')} want={first['id']} body={clip(target.get('body') or '', 80)}")

    # ③ 等同一行原地重开并带答复跑完（唯一 Node 模型：不再有 attempt+1 新行）。
    second = wait_for(
        parked,
        lambda n: n is not None and n.get("status") in ("success", "fail", "cancelled", "skipped"),
        300,
        what="answered node reaches terminal",
    )
    answer_input = (second.get("input") or {}).get("user_answer")
    check(checks, "4. 同一行原地重开（ID 不变）并复用会话；唯一 Node 模型无 attempt 列",
          second.get("id") == first["id"]
          and second.get("session_key") == first.get("session_key"),
          f"id={second.get('id')} first_id={first['id']} session={second.get('session_key')} "
          f"first_session={first.get('session_key')}")
    # 注入口径就是决策里记录的 body：Router 可能把用户原话整理成更明确的指令
    # （已实测出现「用户选择方案 A（原话：「我希望是A」）。…」），两者必须逐字一致，
    # 且必须含用户原话 —— 这才是「用户答复真的进了节点」。
    check(checks, "4b. 答复原样写进重开行的 input（与动作 body 逐字一致）",
          answer_input == (target.get("body") or "") and ANSWER in (answer_input or ""),
          f"user_answer={answer_input!r} action_body={clip(target.get('body') or '', 120)!r} "
          f"activity_id={(second.get('input') or {}).get('user_answer_activity_id')}")

    # ④ 答复真的进了 prompt：节点的输出里出现用户选的方案。
    final_run = runflow(client, task_id)
    check(checks, "5. 带答复重跑成功",
          second.get("status") == "success",
          f"status={second.get('status')} output={clip(output_text(second), 300)}")
    check(checks, "5b. 节点输出里出现了用户选的方案（答复真进了 prompt）",
          CHOICE_MARK in output_text(second) or "方案A" in output_text(second),
          f"output={clip(output_text(second), 300)}")
    check(checks, "5c. Run 投影推进到 success",
          (final_run.get("node_states") or {}).get(NODE_ID) == "success",
          f"node_states={final_run.get('node_states')}")

    # ⑤ 对话面：用户答复作为 kind=user_message 的回合出现在 Router 会话转录里
    #（旧契约的「已把你的答复交给…」回执活动行已随活动流退役，不再作为证据）。
    answer_turn = wait_for(
        lambda: next(
            (text for role, kind, text in client.transcript_texts(task_id)
             if role == "user" and kind == "user_message" and ANSWER in text),
            None,
        ),
        lambda text: text is not None,
        60,
        what="answer visible in transcript",
    )
    check(checks, "6. 用户答复在对话面可见（转录 user 回合含答复原话）",
          answer_turn is not None,
          f"answer_turn={clip(answer_turn or '', 160)}")

    # ⑥ 账本（可选）。G-WTQ 账本表是 runflow_events；同一行原地重开记 node_retried，
    # payload 带 answer_activity_id（不再有 prev_attempt_id / attempt 语义）。
    if db is not None:
        rows = db.query(
            "SELECT type, node_run_id, payload_json FROM runflow_events"
            " WHERE run_id = ? AND node_run_id = ? ORDER BY seq ASC",
            (final_run.get("id"), second["id"]),
        )
        retried = [r for r in rows if r.get("type") == "node_retried"]
        payload = {}
        if retried:
            try:
                payload = json.loads(retried[0].get("payload_json") or "{}")
            except json.JSONDecodeError:
                payload = {}
        check(checks, "7. 账本记了带答复重跑（node_retried payload 对得上）",
              bool(retried) and payload.get("reason") == "user_answer"
              and payload.get("answer_activity_id") == user_act["id"]
              and ANSWER in str(payload.get("answer_excerpt") or ""),
              f"events={[r.get('type') for r in rows]} payload={clip(json.dumps(payload, ensure_ascii=False), 240)}")
        gen_rows = db.query("SELECT execution_gen FROM runflow_nodes WHERE id = ?", (second["id"],))
        gen_after = gen_rows[0]["execution_gen"] if gen_rows else None
        check(checks, "7b. 原地重开 bump 了 execution_gen（DB 专属字段，HTTP 不暴露）",
              gen_before is not None and gen_after is not None and gen_after > gen_before,
              f"execution_gen {gen_before} -> {gen_after}")

    # ⑦ 任务落定。G-WTQ 任务级 waiting_user/paused 已退役（词表只有
    # pending/running/success/cancelled）：成功轮次 Run 结算后任务停 pending 待验收，
    # 用户/Router 显式收口后才 success —— 两者都是有效落点， waiting_user 不是。
    task = wait_for(
        lambda: client.task(task_id),
        lambda t: t.get("status") in ("pending", "success"),
        120,
        what="task settles to pending(待验收) or success",
    )
    check(checks, "8. 任务落在现役词表（pending 待验收 / success；waiting_user 已退役）",
          task.get("status") in ("pending", "success"),
          f"task_status={task.get('status')}")

    return {
        "task_id": task_id,
        "workflow_version": version,
        "first_node_run": {
            "id": first.get("id"),
            "status": first.get("status"),
            "pending_reason": first.get("pending_reason"),
            "session_key": first.get("session_key"),
            "output": clip(output_text(first), 240),
        },
        "answered_node_run": {
            "id": second.get("id"),
            "status": second.get("status"),
            "session_key": second.get("session_key"),
            "input_user_answer": answer_input,
            "output": clip(output_text(second), 240),
        },
        "decision": {
            "id": decision.get("id"),
            "status": decision.get("status"),
            "action_kinds": kinds,
            "latency_ms": decision.get("latency_ms"),
            "target_node_run_id": target.get("node_run_id"),
        },
        "conversation": {
            "user_message_id": user_act.get("id"),
            "answer_turn": clip(answer_turn or "", 200),
        },
        "checks": checks,
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description="G-MT answer_ask isolated acceptance")
    parser.add_argument("--base", required=True, help="隔离实例地址，例如 http://127.0.0.1:7434/mindfs")
    parser.add_argument("--user", required=True)
    parser.add_argument("--root", required=True)
    parser.add_argument("--db", default="", help="可选：mindfs-tasks.db（只读核对账本）")
    parser.add_argument("--json", default="", help="把证据 JSON 写到这个路径")
    parser.add_argument("--quiet", action="store_true")
    args = parser.parse_args(argv)

    def log(line):
        if not args.quiet:
            print(line, flush=True)

    if ":7331" in args.base:
        print("拒绝执行：隔离验收不能打线上 7331", file=sys.stderr)
        return 2
    client = Client(args.base, args.user, args.root)
    if client.health() != 200:
        print(f"隔离实例不可用：{args.base}/health", file=sys.stderr)
        return 2
    db = DB(args.db) if args.db else None

    started = time.time()
    evidence = run_scenario(client, db, log)
    elapsed = round(time.time() - started, 1)
    passed = all(c["ok"] for c in evidence["checks"])
    report = {"pass": passed, "elapsed_s": elapsed, **evidence}
    if args.json:
        with open(args.json, "w", encoding="utf-8") as fh:
            json.dump(report, fh, ensure_ascii=False, indent=2)
    for item in evidence["checks"]:
        print(("PASS  " if item["ok"] else "FAIL  ") + item["check"] + "  | " + item["detail"])
    print(f"\n{'PASS' if passed else 'FAIL'}  elapsed={elapsed}s task={evidence['task_id']}")
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
