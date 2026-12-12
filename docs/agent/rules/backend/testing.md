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
make test-kanban                   # 只跑 internal/kanban（慢，按需）
go test ./server/internal/api/...  # 单包
```

## 分层运行：快反馈 / 影响面触发 / 全量门禁

`server/internal/kanban` 是单包内 245 个测试文件、1220 个用例的重灾区：每个用例原本都要
建临时任务库、跑整套 schema 迁移与清理夹具，包内没有 `t.Parallel`，只能串行。它占
`go test ./...` 的绝大部分，是「每次测试都等很久」的主因。因此分三档：

| 档位 | 命令 | 何时跑 | 覆盖 |
|---|---|---|---|
| 快反馈（每次改完） | `make test-fast` | 默认迭代 | 除慢包外全部包（含 api/controlsync/app），**不含 kanban** |
| 影响面触发 | `make test-changed` | 想更省时 | 改动包 + 反向依赖（依赖它们的包）；影响面过半自动退回全量 |
| 慢包（按需） | `make test-kanban` | 动了 kanban / 提交前自检 | `internal/kanban` 全量 |
| 全量门禁 | `make test`（= `go test ./...`） | 发布 / ship / 合并前 | 全部包，**不降级** |

- **`make test` 与 ship / `scripts/deploy-all.sh` 的全量门禁保持不变**：分层只服务开发内循环，
  不削弱发布保护。慢包从「每次迭代默认跑」移到「按需 / 全量阶段跑」，这是本次唯一的触发
  规则调整。
- `make test-fast` / `make test-changed` 依赖 Go 自带测试结果缓存：没改的包命中 `(cached)`，
  重复跑很快。变异验证仍要 `-count=1`（见下节）。
- `make test-changed` 覆盖改动包及其反向依赖（用 `go list` 的传递依赖反查，改共享包时会
  连带跑调用方）；`go.mod/go.sum` 或根目录 Go 文件变化、依赖图不可得、或影响面超过仓库一半时
  退回全量。发布前以 `make test` 为准。
- 慢包清单用 `MINDFS_TEST_SLOW_PKGS` 可调（逗号分隔正则），默认 `internal/kanban`。
- kanban 夹具复用模板库：测试进程启动时用真实迁移生成一份空任务库，之后每个
  `NewTaskStore` 在目标库不存在时直接复制它（checkpoint 后只拷主文件），跳过逐例重跑整套
  DDL 的 fsync；目标库已存在时一律不覆盖，迁移语义不变。迁移语义专测（`schema_test.go`、
  `*_migration_test.go`）显式退回真实迁移。api/app 测试进程同样启用。实测 kanban
  367s→82s、api 40s→16s（`-count=1`，同机对照）。
- 曾有把 `TMPDIR` 指到 tmpfs 让 kanban 快 6-7 倍的思路（实测 390s→~52s），但会**确定性地**
  触发 kanban 里对时序敏感的用例（如 crash-replay 的 `model calls = 1, want 0`，以及后台
  goroutine 的 `readonly database (DBMOVED)`）：这些是先于本改动存在的时序脆弱点，被提速
  暴露出来。在修掉这些时序假设前，不把 tmpfs 设为默认。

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
