---
name: mindfs-ops
description: 多节点拓扑与健康、定时任务 schedule 与跨节点排障。
---

# mindfs-ops

运维视角：哪些节点活着、定时任务怎么排、跨节点排障。

## 拓扑与健康

- `mindfs status`：本机守护进程健康、版本、角色、主控地址。
- `mindfs nodes`：所有节点的在线态、角色（controller / worker / edge）与直连 / 中继通道。
- `mindfs node info <name>`：单节点详情。
- `mindfs roots list` / `root add` / `root remove`：项目根登记。

角色口径：**控制面只在 controller**。worker 上控制面动作一律 403，
不要试图在 worker 上管理节点或全局配置；edge 是控制面副本，不是第二份真相。

守护进程停服时的只读排障可以显式 `--addr <url>` 直连目标节点；
**写操作没有这条兜底**。

## 定时任务（schedule）

- `mindfs schedule list`：列出定时任务。
- `mindfs schedule create --name <N> --cron <表达式> --agent <A> --prompt <P> [--model <M>] [--enabled]`：
  新建（cron 表达式即触发计划）。
- `mindfs schedule update <id> [--name <N>] [--cron <表达式>] [--agent <A>] [--prompt <P>] [--model <M>] [--enabled]`：
  改定义。
- `mindfs schedule delete <id>`：删除。
- `mindfs schedule run <id>`：立即触发一次。
- `--node <节点>` 把请求路由到目标节点执行；定时任务按节点登记。

定时任务触发的会话是 `schedule` 角色：常规动作可用，**L3 高危一律 fail-closed**
（退出码 **13**），这是设计意图，不是故障。需要人工裁决的定时动作，走审批卡而不是让它硬跑。

## 审批卡（用户裁决，非 CLI）

`mindfs approval` 子命令已移除（2026-12-12 worker 彻底免审批）。高危动作的审批卡只在
聊天 / web 由用户裁决，worker 自身不再产生审批卡。语义仍然成立：chat 的 L3 动作先建卡
再执行（退出码 **12** = 卡已建、未执行），批准后执行为 **0**，拒绝 / 无人值守 fail-closed /
CAS 过期 / 超时为 **13**。拿到 13 就停，把 approval_id 与原因带回用户，不要重复提交。

## 跨节点排障清单

1. `mindfs nodes` 确认目标节点在线、角色对不对。
2. `mindfs status` 确认本机与主控可达。
3. 具体域（会话 / 任务 / workflow）读各自的 skill。
4. 仍不清楚就把 `nodes` + `status` 输出带回用户，不要猜。