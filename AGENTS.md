# MindFS — AI Agent Remote Access Gateway · Result Visualization

Go 后端 + React/TS 前端，Web 静态资源由后端 HTTP 服务。
实例与重启权限见[节点表](#节点表别叫错)，别凭印象写。

@docs/agent/rules/README.md

## 指令入口

本文件是**唯一**的项目指令入口，只有上面的规则索引自动展开；其余按需读取。

- 别新增 `CLAUDE.md` / `GEMINI.md` 这类壳，也别在子目录放第二份 `AGENTS.md`——就近生效会顶掉本文件（`web/tests/agent-docs.test.mjs` 钉住）。角色口径见 [docs/node-roles.md](docs/node-roles.md)。
- 执行计划：**目录即真值**——Active 只在 `docs/plans/`，完成的进 `docs/archive/plans/`；约定见 [docs/plans/README.md](docs/plans/README.md)，完成台账 [PLAN_HISTORY.md](docs/plans/PLAN_HISTORY.md)、部署史 [DEPLOY_HISTORY.md](docs/plans/DEPLOY_HISTORY.md) 按需读取。
- 规则冲突：平台/用户要求优先；安全、权限、节点与部署边界以本文件为准；语言/模块约束以 `docs/agent/rules/` 为准；任务范围以 Active 计划为准。

## 节点表（别叫错）

| 代号 | 实际是 | 主机名 / ssh 用户 | 节点名 | 单元 | 监听 | 重启 |
|---|---|---|---|---|---|---|
| **本机** | Proxmox VM Ubuntu 26.04 | `home.xiaokubao.space` (192.168.1.6；host `ubuntu`) / `xiaokubao` | `home` | system `/etc/systemd/system/mindfs.service` | `127.0.0.1:7331` | `sudo systemctl restart mindfs`，**仅用户执行** |
| **pc-wsl** | WSL Ubuntu 24.04 | `pc.xiaokubao.space` / `nnb` | `pc-wsl` | user `~/.config/systemd/user/mindfs.service` | `127.0.0.1:7331` | `ssh pc-wsl 'systemctl --user restart mindfs'`，Agent 可执行 |
| **fn** | fnOS | `fn.xiaokubao.space` / `xiaokubao` | `fn` | user `~/.config/systemd/user/mindfs.service` | `0.0.0.0:7331` | `ssh fn 'systemctl --user restart mindfs'`，Agent 可执行 |
| **pc** | 同台物理 PC 的 Windows 边控端 | `ssh pc` → 宿主 / `小哭包` | `pc` | 计划任务 `\mindfs`（S4U + Boot/Logon，Session 0） | `config.addr`（`0.0.0.0:7332`） | `schtasks /end` → `/run`；`scripts/deploy-win.sh [V] pc` |
| **hasee** | 另一台 Windows 边控端 | `ssh hasee` → `粘粘包` | `hasee` | 计划任务 `\mindfs`（S4U，Session 0） | `config.addr`（`0.0.0.0:7331`） | 同上，`scripts/deploy-win.sh [V] hasee` |

- **pc / hasee 是边控端，不是 worker**：`role=edge`，控制面请求经配对通道回主控；Windows 上没有源码库。两台共用 `scripts/deploy-win.sh`，安装目录与端口逐台自取。
- **本机不叫 PC**。「PC」= WSL 所在的物理机（`ssh pc` 进宿主，`ssh pc-wsl` 进 WSL）。
- 本机没有 user bus：`systemctl --user …` 报错不代表服务不存在，查 `/proc/$(pgrep -x mindfs)/cgroup`。
- **WSL 与 fn 没有源码库**，永远别在 worker 上编译；唯一分发路径是 `bash scripts/deploy-all.sh`，**不推 `web/dist`**（worker 是 `role=worker`，`GET /` 403）。
- pc / hasee「装上了」与「在跑」是两件事，`deploy-win.sh` 取不到 PID 就明写「未确认」；自己核对 `ssh pc "netstat -ano | findstr :7332"`。
- 判断**本机**跑的是刚装的二进制：`/proc/$(pgrep -x mindfs)/exe` 与 `~/.local/bin/mindfs` 同 inode，且 `GET /mindfs/api/app/update` 的 `current_version` 等于安装版本。

## 构建与部署

```bash
make build          # web dist + go binary
make install        # ~/.local/bin/mindfs + ~/.local/share/mindfs/web/
make build-web      # 仅前端
make test           # Go 测试
make dev            # go run 后端 + Vite 前端
bash scripts/deploy-all.sh   # 收尾全流程：门禁 → 提交推送 → 本机装 → 分发 → 对账
```

- **分工必守**：编译与安装由 Agent 执行；本机 `sudo systemctl restart mindfs` **仅用户执行**（会杀所有 claude 子进程）；WSL / fn 的 user 单元 Agent 可直接重启。
- **代码变更收尾**走 `ship` skill，不要手搓 make/ssh 序列；报告成功前独立核对进程在跑。
- Go 工具链在 `$HOME/.local/share/go`（1.26.5），裸跑 `go` / `make test`，**永远不要** `export PATH=…`。

## 关键架构约束（必守）

1. **ws.go 单读 goroutine**：handler 必须 `go h.handleXxx(...)` 异步派发，同步调用冻结整个连接。
2. **Interrupt 必须加超时**：SDK 内部用 `context.Background()`，调用方必须包超时。
3. **静态资源不 embed**：`make install` 拷到 `~/.local/share/mindfs/web/`，改前端要 `make build-web && make install`。
4. **多账户是配置档，不是安全边界**：API 层不鉴权（用户决策）；`user=` 只分项目/会话/任务库，其余共享；共享须同一实例；`MetaDir()` 账户私有 vs `SharedMetaDir()` 不看账户。见 `docs/multi-user-prd.md`。
5. **控制面只在主节点**：账户表/偏好/节点表在主节点；数据面（项目/会话/任务/文件/agent 池）各机器自有。前端控制面用 `controlPath`（不接受 nodeId），数据面用 `appPath/appURL + nodeId`。worker 的本地记录是数据面，`workflows.json` 仍只由主控权威持有。见 `docs/multi-node-control-plane.md`。
6. **旁路状态逐节点拉，合并只能增量**：`appPath` 不传 `nodeId` 静默打激活节点；整体替换会在节点失败时误清他人状态（`web/tests/cross-node-replying-state.test.mjs`）。
7. **看板任务是对话模型**：新建任务只含一条用户留言，每轮由 Router 决定走 workflow 还是直连 `RunDirectActivity`；阶段/模板已删，冻结列只读。见 `docs/migration/stages-to-conversation.md`。
8. **worktree 会话 repoint**：只在 `--worktree-*` slug 下走 `POST /api/sessions/{key}/repoint`；已在主 slug 时只清 `related_worktree`。四步顺序不可换：Close → 搬文件 → 换绑定+推进游标（事务）→ 清归属。
9. **配置读取落在 `./cli/cmd`**（不是 `server/cmd/mindfs-server`）；`config.json` 缺省路径 `<config-dir>/config.json`，flag 优先于文件。

```
浏览器 ←WS→ ws.go（单读分发）→ usecase → agent pool → claude/codex session
                                            ↓
                                   session manager（SQLite WAL）
```

## 验证与发版

- 验线上行为用 `e2e/live/`（凭证在 `.env`），**不能**用 `e2e/`（隔离实例）替代。
- **改能力面必须联动文档**：增删 MCP 工具 / CLI 动词 / 内嵌 skill 时同步 golden `cli/cmd/testdata/surface_inventory.json` 与 usage、`mindfs-core` skill；门禁 `TestSurfaceInventoryMatchesGolden` 不同步即红。
- 发版走 `apk-release` skill；`GH_REPO` 必须显式指定，私钥只走 `MINDFS_RELEASE_PRIVATE_KEY_FILE`。

## fork 定制

每次 fork 改动三件缺一不可：登记 `docs/upstream-customizations.yaml`（文件 / 改了什么 / **为什么必须保留** / 可见症状）、留针对性测试并写进该组、提交标 `Scope: G-XX`。执行细节与组号取号规则见 [common/commit-and-customization.md](docs/agent/rules/common/commit-and-customization.md)；三件齐了再跑 `make check-upstream`（只看已提交文件：提交前红 = 清单没写全，提交后红 = 定制被覆盖）。

合上游后跑全量门禁；测试红了按清单「为什么必须保留」逐条恢复，**不按上游重写**。