---
name: mindfs-ops
description: 多节点拓扑与健康、定时任务 schedule、审批卡查询与等待。
---

# mindfs-ops

运维视角：哪些节点活着、定时任务怎么排、自己发起的审批卡到哪一步了。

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

## 审批卡（approval）

- `mindfs approval list [--root <R>] [--status <S>]`：自己发起的审批卡（增量，按 updated_at 升序）。
- `mindfs approval get <id>`：单张卡的详情（目标节点、原因、CAS 细节）。
- `mindfs approval wait <id> [--timeout 5m]`：阻塞到终态；总预算默认 5m、上限 30m，每片最多 20s。
- `mindfs approval cancel <id>`：撤回自己的 pending 卡。

语义：

- L3 动作默认**先建卡再执行**：退出码 **12** = 卡已建、动作未执行。
- 用户批准并执行成功：退出码 **0**。
- 用户拒绝、无人值守 fail-closed、CAS 冲突过期、等待超时：退出码 **13**。
- 拿到 13 就停：把 approval_id 与原因带回用户，不要重复提交同一动作。

## 跨节点排障清单

1. `mindfs nodes` 确认目标节点在线、角色对不对。
2. `mindfs status` 确认本机与主控可达。
3. 具体域（会话 / 任务 / workflow）读各自的 skill。
4. 仍不清楚就把 `nodes` + `status` 输出带回用户，不要猜。