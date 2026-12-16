# 后端文件长度与拆分（长期规则）

- **口径**：物理行数，以 `wc -l` 计。
- **软线**：300 行。超过后应在本次工作中判断职责边界并记录明确拆分安排；后续改动不得把它当作无限期搁置的理由。
- **硬线**：500 行。超过必须在合并前拆分。
- **适用范围**：`server/` 与 `cli/` 中所有手写 Go 文件，**包括测试文件**；不按测试、目录或历史状态区分。
  生成产物应放在源码目录之外。
- **门禁只走这两个目录**：`TestAllGoFilesStayBelowTheHardLine` 遍历 `cli/` 与 `server/`，
  仓库根的 `internal/` 不在其中（`internal/profile/profile.go` 900 行、`internal/deploy/setup.go` 778 行
  均在门禁外）。规则口径仍以第 6 条为准；扩到 `internal/` 是单独决定，不是现状。

### 存量状态（2026-12-03 复核）

规则改口径时（2026-10-16）存有 43 个源码 + 18 个测试文件超硬线，当天清零。
之后 `kanban` 与 `api/` 在 11-14 之后继续扩张；2026-12-03 复核为 **51 个手写 Go 文件
（32 个生产、19 个测试）超线**；同日把 kanban 建表语句抽到 `schema.go`，并按职责拆出四个
`kanban` 兄弟文件（meta / ports / prompt / event-lifecycle），五个原文件降到线下；随后 8 个超线
`kanban` 测试文件按场景拆成兄弟测试文件；再一轮把剩余 8 个 `kanban` 生产文件按职责拆开，
`kanban` 清零；随后 api / api/usecase 的 8 个超线文件按职责拆开，随后是 controlsync 的 9 个文件与 app / cli / server cmd 的 8 个文件；
最后 5 个（agent pool、proxy provider-switch、nodes store、update service test）也按职责拆开，
**基线清零，`server/` 与 `cli/` 下手写 Go 文件均 ≤500 行**。机器可读清单与棘轮基线在
[file-size-baseline.txt](file-size-baseline.txt)，由
`TestAllGoFilesStayBelowTheHardLine`（`server/internal/api/workspace_test.go`）执行：
基线内文件只能保持或变短，基线外文件一律 ≤500，基线过期同样失败。
2026-12-03 之前该测试的阈值是 4,000 行，所以「500 行硬线」在 Go 侧长期没有真正执行。

- 新代码立即适用两条线；超线存量的唯一机器清单是 `file-size-baseline.txt`，
  人工拆分安排与历史记录在 `TODO.md`。完成一批时同提交下调/删除基线行。
- 软线区间（300–500）采取「下次动它时顺手拆」，逐项登记在 `TODO.md`，
  与前端同区间文件的口径一致 —— 软线的语义是判据，不是一次性清理项。
  **本区间的文件数会随拆分上升**：把 500+ 的文件拆成两个 300+ 的文件，
  总数只增不减，这不是回归，是软线的正常形态。
- 已论证过边界、再拆会推翻前一轮结论的文件也登记在 `TODO.md` 的「论证过边界」一节，
  附不再拆的理由。

## 超了怎么拆

1. 按 handler 或用例职责拆文件，保持同一领域的实现相邻。
2. 大型 service 按游标、同步、绑定、搜索等内聚子逻辑拆分。
3. 纯类型与常量放入职责明确的模块，避免为了行数拆散紧密协作的代码。

执行原则：小批拆分并运行 `make test`；改动 SQLite 前先说明回滚方式。
