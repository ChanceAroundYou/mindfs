# 后端测试规范（长期规则）

> Scope IDs: G-YU（claimed 2026-12-12T08:30Z）

- 位置：与被测文件同目录 `xxx_test.go`；契约测试（如 `workspace_test.go` 的共享实例/分区断言）
  是防退化的另一半，删测试即删约束。
- 命令：迭代时用 `make test-changed` 或 `make test-fast`；发布门禁用 `make test`（Go 全量，
  语义不变）。改 `ws.go` handler 后必跑对应包测试 + 手查 goroutine 派发。
- 新增 handler/usecase 必须同批加测试；`role_test.go`（控制面表）、`workspace_test.go`
  （账户分区）、`startup_config_test.go`（启动配置）三类契约测试不许降级为跳过。

```bash
make test-changed                  # 只跑 git 改动波及的包（默认基线 origin/main）
make test-fast                     # 除慢包外的全部 Go 包（约 1-1.5min）
make test                          # Go 全量（发布门禁）
make test-mindfs                   # mindfs 项目主控与工作流测试
make test-mindfs-sharded           # 同包全量，按可用 CPU 分组并逐项核对结果
go test ./server/internal/api/...  # 单包
```

## 分层运行：快反馈 / 影响面触发 / 全量门禁

mindfs 项目主控与工作流测试对应 Go 包 `server/internal/kanban`，有两千多个用例，覆盖独立任务库、迁移、工作树和真实子进程。按改动选择开发期反馈范围，发布仍跑全量。

| 档位 | 命令 | 何时跑 | 覆盖 |
|---|---|---|---|
| 快反馈（每次改完） | `make test-fast` | 默认迭代 | 除慢包外全部包（含 api/controlsync/app），**不含 mindfs 项目工作流包** |
| 影响面触发 | `make test-changed` | 想更省时 | 纯测试改动只跑所属包，业务代码改动包含反向依赖，影响面过半自动退回全量 |
| 慢包（按需） | `make test-mindfs` | 动了项目工作流 / 提交前自检 | `internal/kanban` 全量 |
| 慢包并行（按需） | `make test-mindfs-sharded` | 内存充足时的快速反馈 | 同包全部顶层测试，按历史耗时分组 |
| 全量门禁 | `make test`（= `go test ./...`） | 发布 / ship / 合并前 | 全部包，**不降级** |
| 全量 Go + Web 门禁 | `make test-all` | 发布 / ship / 合并前 | Go 全量测试与 Web 类型检查、Vitest 并行运行 |

- **`make test` 始终执行全量 Go 测试**。`make test-all` 并行执行 `make test` 和 `make test-web`；
  `scripts/deploy-all.sh` 使用 `make test-all`。分层只服务开发内循环，不削弱发布保护。
- `scripts/deploy-all.sh` 通过 `make test-all` 并行跑完整 Go 与 Web 门禁；任一失败都会阻止后续发布步骤。
- `make test-fast` / `make test-changed` 依赖 Go 自带测试结果缓存：没改的包命中 `(cached)`，
  重复跑很快。变异验证仍要 `-count=1`（见下节）。
- `make test-changed` 在 Go 变更仅涉及 `*_test.go` 时只跑所属包。其他 Go 改动覆盖改动包及其反向依赖（用 `go list` 的传递依赖反查，改共享包时会
  连带跑调用方）；`go.mod/go.sum` 或根目录 Go 文件变化、依赖图不可得、或影响面超过仓库一半时
  退回全量。发布前以 `make test` 为准。
- 慢包清单用 `MINDFS_TEST_SLOW_PKGS` 可调（逗号分隔正则），默认 `internal/kanban`。

`test-mindfs-sharded` 依赖 Python 3 和 Go，按可用 CPU 自动分组。1 核用 1 组，2～3 核或容量未知用 2 组，至少 4 核用 4 组。可通过 `MINDFS_TEST_SHARDS` 指定 1～8 组。Linux 取进程可用核数和 cgroup v2 CPU 配额的较小值。配额不可读或格式异常时，自动分组最多用 2 组。至少 4 核且实际使用多组时，测试进程默认用 `GOMAXPROCS=2`，保留用户显式设置。编译和枚举沿用原环境。

每次只编译一次测试二进制，然后获取完整测试清单。各组独立运行，漏跑、重复、失败或异常退出都会使整轮失败。每组列出跳过的顶层用例和耗时最长的三项。历史耗时只用于分组，新增测试自动纳入。它不使用 Go 测试结果缓存，发布门禁仍执行常规全量测试。旧入口 `test-kanban`、`test-kanban-sharded` 和变量 `MINDFS_KANBAN_SHARDS` 保留兼容，新变量优先。

### 项目工作流测试夹具

- 收尾测试按进程构建文档版和代码版两个 Git 初始快照。每例复制到自己的目录，提交、合并、审批和复核仍在独立仓库执行。
- 验证引擎测试一次使用离线空缓存沙箱，同时检查根包成功、子包失败和输出脱敏；成功 `git-diff-check` 路径继续校验完整回执字段，避免重复冷编译 Go 测试框架。
- 更新分组耗时时要核对并行子用例的实际用时。Go 的顶层计时会排除暂停后并行执行的子用例。

### 任务库夹具

- kanban、api 和 app 的 TestMain 用真实迁移建空库，在 WAL 合并并关闭后注册只读镜像。仅在同一进程、模板专属目录和新建库三项都满足时，才直接复用迁移结果。每个库仍有独立文件和连接。
- 首次打开这个临时副本使用 WAL 和 `synchronous=NORMAL`，省去每次提交时的断电持久化开销。重开已有库、指定旧模板和真实迁移仍用默认同步级别。涉及持久化或升级的用例用 `realMigrate(t)`，显式覆盖真实建库路径。
- 用例拥有 Service 时，注册 `cleanupTestService(t, svc)`，由它排空写入、关闭 Router 和数据库连接。需要模拟重启时，在打开新库之前调用 `closeTestService(t, svc)`。
- 保留系统临时目录，避免全局改用 tmpfs 改变工作树与恢复测试的时序。
- 旧库演练的测试数据按库批量提交，迁移和中断后的恢复仍使用真实磁盘库。相互独立的
  九个中断点可并行，加入新场景前确认工作目录、数据库和全局环境均不共享。

## 验证测试守得住：变异必须因正确原因变红

「注入一个已知错误改法 → 测试变红」只证明**有东西红了**，不证明红在那条改法上。同一批
输入经常有多条守卫，去掉一条会让另一条接手，测试照样红 —— 报「已变异验证」而实际守的是
别的分支。

- **断言失败原因**，不只断言失败。去掉形状检查后改由「版本不一致」拒绝时，测试若只写
  `if err == nil` 就永远绿；要断言错误文本里出现「形状」这类判据词。
- **变异时必须 `-count=1`**。Go 测试缓存不追踪测试里 `exec` 出去的非 Go 输入
  （2026-11-23 实测：脚本改成 `exit 1`，不带 `-count=1` 仍报 `(cached)` 且绿）。
  `scripts/mutate.sh` 已带，手搓的变异 run 别忘了加。
- 变异**还原后再跑一次**确认复绿；只删注入不重跑，等于没验「红是注入引起的」。
