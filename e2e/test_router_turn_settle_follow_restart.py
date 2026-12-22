#!/usr/bin/env python3
"""W5-C：长回合中途断电（kill -9 整棵进程树）+ 重启恢复。

从 `test_router_turn_settle_follow.py` 拆出来只为守住 500 行硬线：共用取证工具
（事件/决策读取、摘要判据、wait_for）仍在那个文件里，这里只放 C 场景自己的机械部分。

期望（G-WTQ 最终契约，由原 W5-1 C 三条断言迁移）：
  1. 重启后 5 min 内启动对账给这个 Run 留下 `startup_reconcile` 事件，
     载荷显示它被处理（resumed=重排续跑 / unknown=停成 recovery_required 待裁决）；
  2. 被打断的回合不被静默丢失：恢复的执行最终跑成功（节点行 status=success）。

G-WTQ 契约注记：旧断言（回复行 cancelled + 含「进程重启」的活动说明 + 监管自动
retry_direct）依赖已退役的机制——task_activities 活动流与直连执行器。内置单节点
Workflow 的回复绑定 Run（SetWorkflowLink），重启后走 workflow 恢复路径（续跑或
停放 + Router 裁决），因此 turn_interrupted（只落 run_id 为空的孤儿直连回复）
不再出现；retry_direct 也已从动作面移除。
"""

from __future__ import annotations

import os
import subprocess
import time

from test_router_turn_settle_follow import (
    clip,
    decision_kinds,
    decisions,
    event_payload,
    events,
    parse_ts,
    result,
    wait_for,
)

C_PROMPT = (
    "这是一次崩溃恢复压测，请严格按顺序执行，不要提问、不要省略、不要合并：\n"
    "连续执行 12 次 Bash 工具调用。第 n 次（n=1..12）的命令是 `sleep 30 && echo TICK <n>`"
    "（把 <n> 换成序号），timeout 参数设为 60000。必须等上一次返回后再发起下一次。\n"
    "12 次全部跑完后，只回复一行：DONE 12"
)


def thread_children(pid):
    """一个进程所有线程的 children 并集：Go 运行时从任意线程 fork，只看主线程会漏掉 CLI 子进程。"""
    children = []
    try:
        tids = os.listdir(f"/proc/{pid}/task")
    except OSError:
        return children
    for tid in tids:
        try:
            with open(f"/proc/{pid}/task/{tid}/children", encoding="ascii") as fh:
                children.extend(fh.read().split())
        except OSError:
            continue
    return children


def process_tree(pid):
    """整棵进程树（含 claude CLI 子进程）。模拟断电时只杀父进程不够：子进程会继续跑。"""
    seen, stack = [], [pid]
    while stack:
        current = stack.pop()
        for child in thread_children(current):
            try:
                child_pid = int(child)
            except ValueError:
                continue
            if child_pid not in seen:
                seen.append(child_pid)
                stack.append(child_pid)
    return seen


def iso_control(repo, iso_root, iso_port, iso_src, action, timeout=900):
    # 白名单环境，不继承调用者：本会话的 ANTHROPIC_* / CLAUDE_* 是临时值，带进实例会
    # 改变模型路由（实测：继承后 agent 走的是调用者的中转，不是实例自己的登录态）。
    env = {
        key: os.environ[key]
        for key in ("HOME", "USER", "LOGNAME", "PATH", "LANG", "SHELL", "TMPDIR")
        if key in os.environ
    }
    env.update({
        "MINDFS_ISO_ROOT": iso_root,
        "MINDFS_ISO_PORT": str(iso_port),
        "MINDFS_ISO_SRC": iso_src,
        "MINDFS_ISO_KEEP": "1",
    })
    return subprocess.run(["bash", os.path.join(repo, "scripts", "mindfs-iso.sh"), action],
                          env=env, capture_output=True, text=True, timeout=timeout)


def scenario_c(client, db, opts):
    if ":7331" in opts.base:
        raise SystemExit("拒绝在线上实例上 kill -9：--base 指向 7331，本脚本只动隔离实例")
    if not (opts.iso_root and opts.iso_port and opts.iso_src):
        raise SystemExit("C 场景需要 --iso-root / --iso-port / --iso-src：它会 kill -9 并重启实例")
    mode = (client.router_status().get("supervision_mode") or "").strip()
    if mode != "on":
        raise SystemExit(f"C 场景要求 router.supervision.mode=on（当前 {mode!r}）：先改实例 config.json 再重启")
    started = time.time()
    task_id = client.create_task("W5-C 重启恢复")
    client.post_message(task_id, C_PROMPT, choice="disabled")
    evidence = {"task_id": task_id}
    wait_for(lambda: client.task(task_id), lambda t: (t or {}).get("status") == "running",
             180, "task running (C)")

    # 等内置单节点 Workflow 的节点行真的进入 running（回合已开始、CLI 已起）再断电。
    # 直连回合不再落 agent_reply 活动行；公开证据面是 runflow 节点行。
    def running_nodes():
        return client.node_runs(task_id)

    nodes = wait_for(running_nodes, lambda ns: any(n.get("status") == "running" for n in ns),
                     240, "runflow node running (C)")
    evidence["running_node"] = next(n.get("id") for n in nodes if n.get("status") == "running")
    time.sleep(60)  # 让 CLI 真的在跑（至少完成一次工具调用）

    pid_path = os.path.join(opts.iso_root, "server.pid")
    with open(pid_path, encoding="ascii") as fh:
        server_pid = int(fh.read().strip())
    tree = process_tree(server_pid)
    for pid in [server_pid] + tree:
        try:
            os.kill(pid, 9)
        except OSError:
            pass
    evidence["killed"] = {"server_pid": server_pid, "descendants": len(tree)}
    killed_at = time.time()

    start = iso_control(opts.repo, opts.iso_root, opts.iso_port, opts.iso_src, "start")
    evidence["restart_ms"] = int((time.time() - killed_at) * 1000)
    evidence["restart_exit"] = start.returncode
    if start.returncode != 0:
        evidence["restart_tail"] = clip((start.stderr or start.stdout or "").strip(), 800)
        return result("C", False, evidence, int((time.time() - started) * 1000),
                      notes="实例没能重新起来")

    wait_for(lambda: client.health(), lambda code: code == 200, 180, "isolated health (C)")

    # 启动对账对该 Run 作出处理：崩溃时 run 有 open 节点行，启动对账必落一条
    # startup_reconcile 事件（InstanceKey=RunID，幂等），载荷记录这个 run 被怎么处理：
    # resumed=重排续跑（无副作用的安全重放），unknown=停成 recovery_required 待裁决。
    reconciled = wait_for(lambda: events(db, task_id, "startup_reconcile"),
                          lambda rows: bool(rows), 300, "startup_reconcile within 5 min (C)")
    payload = event_payload(reconciled[0])
    resumed = int(payload.get("resumed") or 0)
    unknown = int(payload.get("unknown") or 0)
    evidence["startup_reconcile"] = {
        "latency_s": round(time.time() - killed_at, 1),
        "open_node_runs": payload.get("open_node_runs"),
        "resumed": resumed,
        "unknown": unknown,
        "payload_keys": sorted(payload.keys()),
    }
    c1 = resumed + unknown > 0

    # 恢复出来的执行最终跑成功——最终契约下这就是「回合没被静默丢失」的用户可见结果。
    # 两条路都收敛到同一终点：续跑 → 节点重派发自行完成；停放 → Router（supervision
    # on）可 retry_node 那一行。旧的 retry_direct 自动重开已随直连执行器退役。
    def final_node():
        for n in client.node_runs(task_id):
            if n.get("id") == evidence["running_node"]:
                return n
        return {}

    terminal = ("success", "fail", "cancelled", "skipped")
    try:
        final = wait_for(final_node, lambda n: bool(n) and n.get("status") in terminal,
                         1200, "recovered run settled (C)")
    except TimeoutError:
        final = final_node()
    evidence["final_node"] = {"status": final.get("status"),
                              "pending_reason": final.get("pending_reason")}

    # 重启后的跟进决策只作尽力证据（LLM 驱动，kind 不固定）：旧断言钉死 retry_direct，
    # 现在只记录实际发生了什么。
    follow_up = [d for d in decisions(db, task_id)
                 if parse_ts(d.get("created_at")) >= killed_at]
    evidence["router_decisions_after_restart"] = [
        {"id": d["id"], "trigger": d["trigger_kind"], "status": d["status"],
         "kinds": decision_kinds(d)} for d in follow_up
    ]
    reconciled_at = parse_ts(reconciled[0]["created_at"])
    settled_after = [e for e in events(db, task_id, "turn_settled")
                     if parse_ts(e["created_at"]) >= reconciled_at]
    evidence["turn_settled_after"] = len(settled_after)
    c2 = final.get("status") == "success"
    return result(
        "C", c1 and c2,
        evidence, int((time.time() - started) * 1000),
        notes=("；".join(filter(None, [
            "" if c1 else "startup_reconcile 未显示处理了这个 run",
            "" if c2 else f"恢复的执行没有跑成功（终态 {final.get('status') or '无'}）",
            f"对账延迟 {evidence['startup_reconcile']['latency_s']}s，resumed={resumed}/unknown={unknown}",
        ])) or "恢复断言全过"),
    )
