# 跨节点 dispatch（方案 C）舰队状态 — 2026-12-09

本文件记录节点改名收官后，跨节点 dispatch 在真实舰队上的实测状态与未决阻塞。
配套回执：同目录 `cross-node-pcwsl-isolated.receipt.json`、`cross-node-hasee-unreachable.receipt.json`。

## 已实测（新二进制，隔离 localhost 双实例）

在控制器上用**已构建的新二进制** `v0.5.7-4000-167-gc8344421` 起两个隔离实例
（origin 17491 / target 17492，仅 loopback、无 token、不动生产），走真实
`/local/api/agent/dispatch` → `AgentRouter.DoNodeHeaders` → 目标 `/api/dispatch/jobs`
路径：

- 成功（logical node `pc-wsl`）：`status=ok`、`exit_code=0`、`transport=node`、
  `executed_on=pc-wsl`、真实 `claude` 子会话执行、`reply_text=PONG`。
  回执：`cross-node-pcwsl-isolated.receipt.json`。
- 失败（node `hasee`，URL 不可达）：`status=node_unreachable`、`exit_code=7`。
  回执：`cross-node-hasee-unreachable.receipt.json`。

结论：新二进制的 origin→目标网关、轮询、job store、退出码 7/8 映射在真实 HTTP 上成立。

## 真实舰队二进制状态

| 节点 | 运行版本 | 说明 |
|---|---|---|
| home（控制器） | `v0.5.7-4000-150-g168da6e5`（旧） | 进程映射的是已删除 inode；**缺** dispatch origin 端点（seam 在 `b0b0df8e` 才加入） |
| pc-wsl | `v0.5.7-4000-167-gc8344421`（新） | worker，`dispatch.remote` 未配置 → 目标端点默认关闭 |
| fn | `v0.5.7-4000-167-gc8344421`（新） | 同上 |
| hasee | — | SSH 超时，不可达；真实跨节点只能记 exit 7 |

## 未决阻塞（真实硬件上的 `--node pc-wsl/fn`）

真实跨节点要求两端都满足，当前都缺：

1. **origin 必须是新二进制 daemon**：`mindfs dispatch --node <n>` 交给本机 daemon 网关，
   控制器仍是旧 daemon → 无该端点。需控制器升级 + `sudo systemctl restart mindfs`
   （仅用户执行，会终止本会话）。
2. **共享 node token + 目标端 `dispatch.remote` 开启**：非 loopback/中继调用按 token 鉴权，
   无 token 时目标端只接受 loopback。创建 token = 新建密钥，属硬边界，需用户明确授权。

## 维护窗口步骤（需用户执行/授权）

```bash
# 1) 控制器升级重启（用户执行；仅用户可 restart 本机）
cd ~/projects/mindfs && make build && make install
sudo systemctl restart mindfs
~/.local/bin/mindfs --version   # 期望 v0.5.7-4000-167-gc8344421

# 2) 共享 node token（需授权后再做）：在 home / pc-wsl / fn 写同一份 600 权限文件，
#    并在各 config.json 增加：
#    "dispatch": {"remote": {"enabled": true, "node_token_file": "<绝对路径>"}}
#    然后重启各机 daemon。

# 3) 真实跨节点回执（token 就绪后）
#    从控制器经 UI/MCP 的 node 选择器，或 dispatcher CLI 指定 --node pc-wsl / --node fn，
#    跑 claude sonnet 的 PONG 冒烟，结果另存本目录。
```

## 配置注意

- `nodes.json` 里每个节点的 `url` / `relayUrl` 必须带基址前缀（如 `.../mindfs`）。
  隔离测试中不带前缀时，转发路径变成 `/api/dispatch/jobs`，目标端 404（`node_incompatible`）。
  生产 relay URL 天然带前缀，故不受影响，但手写节点行时需注意。

## 遗留

- 旧 SSH 别名 `ubuntu` / `wsl`：本轮保留为兼容别名，删除留待舰队验证后由用户决定。
- 系统 hostname 仍为 `ubuntu`（`/etc/hosts`、LXC 配置、`ostype: ubuntu` 枚举一律未动），
  改动放用户维护窗口。
- 既有 `receipts/wsl/` 为历史记录，按「历史文档不动」保留原目录名。