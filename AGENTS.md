# MindFS — AI Agent Remote Access Gateway · Result Visualization

Go 后端 + React/TS 前端，Web 静态资源由后端 HTTP 服务。本文件是**唯一**的项目指令入口，只放
「必须自动看见」的事实与指针；细节一律在引用文件里，别往回堆。

@docs/agent/rules/README.md

## 入口约定

- 别加 `CLAUDE.md` / `GEMINI.md` 壳，也别在子目录放第二份 `AGENTS.md`——就近生效会顶掉本文件（测试钉住）。
- 执行计划**目录即真值**：Active 只在 `docs/plans/`，完成的进 `docs/archive/plans/`。约定见 [docs/plans/README.md](docs/plans/README.md)，完成台账 [PLAN_HISTORY.md](docs/plans/PLAN_HISTORY.md)、部署史 [DEPLOY_HISTORY.md](docs/plans/DEPLOY_HISTORY.md) 按需读取。
- 冲突时：平台/用户要求优先；安全、权限、节点与部署边界以本文件为准；语言/模块约束以 `docs/agent/rules/` 为准；任务范围以 Active 计划为准。

## 节点与权限（细节见 [docs/node-roles.md](docs/node-roles.md)）

- **本机不叫 PC**。「PC」= WSL 所在的物理机：`ssh pc` 进宿主，`ssh pc-wsl` 进 WSL。
- **pc / hasee 是边控端（`role=edge`），不是 worker**；Windows 上没有源码库。
- **WSL 与 fn 没有源码库**，永远别在 worker 上编译；唯一分发路径 `bash scripts/deploy-all.sh`，不推 `web/dist`。
- 主控先核对服务归属。系统级重启仅用户执行，迁移后用 `systemctl --user restart mindfs`。重启会中断托管会话，授权后按节点文档操作。WSL / fn 为用户服务。
- 「装上了」≠「在跑」：`deploy-win.sh` 取不到 PID 就明写未确认；Linux 侧核对 `/proc/$(pgrep -x mindfs)/exe`，pc 用 `ssh pc "netstat -ano | findstr :7332"`。

## 构建

```bash
make build          # web dist + go binary
make install        # ~/.local/bin/mindfs + ~/.local/share/mindfs/web/
make build-web      # 仅前端（改前端后必须重装才生效）
make test           # Go 测试
bash scripts/deploy-all.sh   # 收尾全流程：门禁 → 提交推送 → 本机装 → 分发 → 对账
```

代码变更收尾走 `ship` skill，不手搓 make/ssh 序列；报告成功前独立核对进程在跑。
Go 工具链在 `$HOME/.local/share/go`（1.26.5），裸跑 `go` / `make test`，**永远不要** `export PATH=…`。

## 关键架构约束（判据与症状见 [docs/architecture.md](docs/architecture.md)）

1. ws.go 单读 goroutine：handler 一律 `go h.handleXxx(...)` 异步派发，同步调用冻结整条连接。
2. Interrupt / Cancel 必须包超时：SDK 内部用 `context.Background()`。
3. 静态资源不 embed：改前端要 `make build-web && make install`，光重启不换页面。
4. 多账户是配置档不是安全边界；共享数据必须同一份实例。项目根下的 `.mindfs` 归程序所有。
5. 控制面只在主节点：`controlPath` 不带 `nodeId`，数据面用 `appPath/appURL + nodeId`。
6. 旁路状态逐节点拉，合并只能增量——整体替换会在节点失败时误清他人状态。
7. 普通建卡按结构化选择首发，默认单 Worker。Project Router 自动管理项目任务，显式项目建卡由它规划。同项目汇报只需目标任务和正文，按进度事件处理。
8. worktree repoint 四步顺序不可换：Close → 搬文件 → 换绑定+推进游标 → 清归属。
9. 配置读取改 `./cli/cmd`，不是 `server/cmd/mindfs-server`。

```
浏览器 ←WS→ ws.go → usecase → agent pool → claude/codex session → session manager（SQLite WAL）
```

## 验证与发版

- 验线上行为用 `e2e/live/`（凭证在 `.env`），不能用 `e2e/`（隔离实例）替代。
- 增删 MCP 工具 / CLI 动词 / 内嵌 skill 必须同步 golden `cli/cmd/testdata/surface_inventory.json` 与文档，否则 `TestSurfaceInventoryMatchesGolden` 判红。
- Router 工具面另钉一份 `server/internal/mindfs/testdata/router_surface.json`（`server/internal` 包 cli 引不到，进不了上面那份），由 `TestRouterToolSurfaceMatchesGolden` 判红。
- 发版走 `apk-release` skill；`GH_REPO` 必须显式指定，私钥只走 `MINDFS_RELEASE_PRIVATE_KEY_FILE`。

## fork 定制

三件缺一不可：登记 `docs/upstream-customizations.yaml`、留针对性测试、提交标 `Scope: G-XX`。
执行细节见 [common/commit-and-customization.md](docs/agent/rules/common/commit-and-customization.md)。
`make check-upstream` 只看已提交文件：**提交前红 = 清单没写全，提交后红 = 定制被覆盖**。
合上游后测试红了按清单「为什么必须保留」逐条恢复，不按上游重写。