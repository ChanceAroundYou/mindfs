# #317 发布阻塞记录

时间：2026-12-28（Asia/Shanghai）。状态：**blocked，未发布**。

## 对象与范围

本次任务隔离树：`/home/xiaokubao/projects/mindfs/.worktree/task-317-f26b9ff9`。基线为本地已提交 main `fc7d4bdbf01d15d30499dc488c3d6c625e06cf19`，tree `c1592a1da200ad22537241b20ebae5337a006852`；`git ls-remote origin refs/heads/main` 返回 `7f21022878d49f18aa4d9d3b97d676a9ddf6cc36`，该远端点是本地基线祖先。

#313 来源 `55798cd62cfd9bc4e1d045dee15adc47c8f0f189`，tree `655b7f0623183cc8cbb7168b294a55753f2ca3ec`；与基线 merge-base 为 `94ab4bc7fe88cae9b5e191b132f6e03bc3356e09`。#315 旧候选 `32c4f8338902bfa450cbf295f48b8ce2f04e9b2a` 不为基线祖先；直接比较旧候选与基线有 64 个路径差异，不能用旧候选覆盖主干。#315 的回执位于 `870853b5:docs/analysis/owner-evidence-315-integration.md`，记录 #313 独立复核未通过，以及实际登记、恢复、积压证据等待负责人核实。

新候选 `d3ad1e1579868f8ebe5cb5bb3365e4f553b93f07`，tree `e83c8a84890f1f6172ae2c92a623c7c6a61725ac`，父提交依次为基线与 #313 来源。相对基线的完整差异为 5 个路径、903 行新增和 18 行删除：

```text
A docs/analysis/project-router-owner-evidence-verification-tests.txt
A docs/analysis/project-router-owner-evidence-verification.md
A server/app/project_owner_evidence_test.go
A server/internal/kanban/project_closeout_owner_binding_test.go
M server/internal/kanban/project_closeout_owner_evidence.go
```

三份 server 文件与 #313 来源逐文件 `git diff --exit-code` 退出 0；基线与候选 `web` tree 均为 `b714da699a0b593357ab9129e568bf8856654e03`，`git diff --exit-code fc7d4bdb HEAD -- web` 退出 0。基线到候选的三方合并保留基线后续修改。

## 门禁与复核

在隔离树通过 `npm ci --prefer-offline --no-audit --no-fund` 安装依赖，退出 0，`added 691 packages in 33s`。分别切到基线、候选执行 `(cd web && ./node_modules/.bin/vitest run tests/css-entry-hub.test.mjs)`，均退出 1：

```text
FAIL  tests/css-entry-hub.test.mjs > index.css 拼接结果与拆分前基线加 KaTeX 降级样式逐字节一致
AssertionError: src/index.css 的拼接结果与已确认的样式基线不符
Test Files  1 failed (1)
Tests  1 failed | 3 passed (4)
```

候选执行 `go run ./scripts/check-upstream` 退出 1：

```text
✗ 未覆盖的 delta 文件：2 / 4996
    docs/analysis/project-router-owner-evidence-verification-tests.txt
    docs/analysis/project-router-owner-evidence-verification.md
✗ check-upstream 未通过：2 个 delta 文件未被任何组登记
```

两项均是发布前阻塞，未改样式基线或跳过门禁。#313/#315 的独立复核仍未取得通过结论；候选的发布前独立复核、实际登记及恢复、积压证据需要负责人核实。上线后还需负责人在实际项目主对话对 #300、#304、#313 当前 Run 完成分页至末页 snapshot，另核验负向拒绝边界；这不替代发布前复核。

定向 Go 测试曾与基线切换并发，不能作为候选验证结果；Go 全量、Web 全量、构建与发布脚本门禁未完成。候选的正反例、分页和快照须在固定候选上重新运行并记录。

## 运行与恢复位置

主控系统单元 `ActiveState=inactive`、`UnitFileState=disabled`、`MainPID=0`；用户单元 `ActiveState=active`、`UnitFileState=enabled`、`MainPID=21732`；`ss -lntp 'sport = :7331'` 显示监听 PID 21732。`mindfs status` 返回版本 `v0.5.7-6000-1099-g7f210228`，另有 7331 bind 占用历史状态；该 PID 与服务单元监听相符。检查时 systemd user 无在途 job，未见 deploy-all 进程；受管会话列表显示其他会话存在，发布重启前须再次对账和安排恢复。

主根 main 工作区七个 Web 文件已有未提交修改，保持原状。脚本默认目标 `pc-wsl hasee-wsl fn pc hasee home`，会推送、安装、分发及重启；恢复前必须核实本次既定目标与禁重试范围，并确认脚本的暂存目录清理符合数据边界。当前未合入 main、未推送、安装、分发或重启；未产生部署回执。用户已授权本次范围内合并、部署与允许的用户服务重启，无需重复询问该授权。

恢复从本隔离树的候选 `d3ad1e1579868f8ebe5cb5bb3365e4f553b93f07` 开始：先解决上述门禁并取得必要独立复核，再重新核对实时 main、远端、工作区、在途发布及目标范围；任何新增主干进展均须重新集成与验证。任务运行时报告负责人解析不可用（`owner_unknown`），未猜测负责人或发送会话消息。

## 续接：2026-12-28 发布前隔离验证

以下是对上述历史记录的增补，不改写原时点结论。受测提交 `20b0b5512b3b244a9b28934641e65acb73726c8c`，tree `aa618bb95061ab2ec86872c02ff6cde18ed736c8`，父提交为原报告 `c2bf7e92d38e9fe951c15ee6c9ced84bf3e721d6`。受测时以 `fc7d4bdbf01d15d30499dc488c3d6c625e06cf19` 为 main 基线，完整差异为原报告五文件，加本报告、`docs/upstream-customizations.yaml`、`web/tests/css-entry-hub.test.mjs`，共 8 路径、969 行新增、19 行删除。server tree `865aaf892407658619b6dc179e6716eaeb560de7`，web tree `c2a754cbd79f2201e5d62895fe9072d3a8992d3a`。

`6a6a7182`、`55798cd6`、`32c4f833` 的 server tree 同为 `37b0f289209c835a61b20f6fa5098dac6f669bf8`；受测候选的 server tree 不同，因为保留了基线后来对 `server/internal/api/stream_hub_queue.go`、`stream_hub_steer.go`、`stream_hub_steer_test.go`、`stream_hub_types.go`、`ws_session_message.go`、`ws_session_steer.go`、`ws_session_steer_test.go` 的变更。`git diff --exit-code 6a6a7182 20b0b551 -- server/app/project_owner_evidence_test.go server/internal/kanban/project_closeout_owner_binding_test.go server/internal/kanban/project_closeout_owner_evidence.go` 退出 0；这三文件的 blob 依次为 `a2eac7f067cf1a3e822fc25044407ed4364e864a`、`a55daf11aba628489b491b0e23451873c51d5b15`、`721a88dceedcfe7206a20b403da733530e387701`，与来源一致。

CSS 历史取样 `dac4071b3ccebed17d4ce3bf53dde6d372b8504f`，原期望 48210 字节，展开实际 48266 字节，完整差异是 meadow 的 `--menu-solid-bg: #fffdf7;` 和 moss 的 `--menu-solid-bg: #f6f8f1;` 两行。`git blame` 将两行定位到主干 `94ab4bc7fe88cae9b5e191b132f6e03bc3356e09`；该提交同时将项目选择菜单背景改用此变量。受测提交固定插入两行并断言两个锚点唯一，保留历史取样与逐字节比较。独立单字节扰动验证输出 `fixed expected matches; one-byte unexpected change rejected`。

固定受测提交执行结果：

```text
(cd web && ./node_modules/.bin/vitest run tests/css-entry-hub.test.mjs)  # exit 0
 Test Files  1 passed (1)
      Tests  4 passed (4)

go run ./scripts/check-upstream  # exit 0
✓ 全部通过：4997 个 delta 文件被 667 组完整覆盖

(cd web && ./node_modules/.bin/tsc --noEmit -p tsconfig.json)  # exit 0，无输出

go test ./server/app ./server/internal/kanban -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$' -count=1 -v  # exit 0
--- PASS: TestProjectOwnerEvidenceWorkspace (10.67s)
ok  mindfs/server/app  11.230s
--- PASS: TestProjectOwnerEvidenceReadBinding (13.15s)
ok  mindfs/server/internal/kanban  13.775s
```

绑定测试的 workspace、timed_registration、delegated 正例，以及 wrong_account、wrong_owner、no_owner_proof、static_claim、delegated_mismatch、expired、revoked、unavailable、reissued、decision_changed、root_rebound、capability_lost 均通过。隔离工作台测试两任务分别连续读取 3 页与 4 页，重复读取的各自 snapshot 一致、两任务 snapshot 不同；也检查错 Run、分页中版本变化、撤权和分支不匹配。上述是 fixture 结果。

```text
(cd web && npm test)  # exit 1
 FAIL  tests/session-bottom-bar.test.mjs > 等待、流式和回复完成之间切换，每轮只有一组复制和 Fork
Error: Test timed out in 5000ms.
 FAIL  tests/task-icons-inventory.test.mjs > taskIcons export inventory stays aligned with its public exports
AssertionError: Expected values to be strictly deep-equal:
 Test Files  2 failed | 413 passed | 5 skipped (420)
      Tests  2 failed | 1694 passed | 6 skipped (1702)
```

全量测试运行期间存在其他工作树的 Go 测试及高系统负载；不能仅凭超时认定根因。图标清单失败提示 `workspaceCardSurfaceStyle` 与 `worktreePillStyle` 导出清单不一致。未修改其他任务代码。

```text
go test ./...  # 被中止，exit 130；未完成
--- FAIL: TestSupervisorWaitsLongerOnConflictAndStopsOnContext (0.14s)
    supervisor_test.go:100: runs = 1, want 2 (conflict delay must dominate the 5ms restart delay)
FAIL    mindfs/server/internal/channels/feishu  4.393s
```

该 Go 全量测试已出现失败且仍运行时，发现主干发生重大前移；为避免继续占用资源执行已过期候选而中断，不能报告全量结果通过。

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" make build  # exit 0
✓ built in 4m 30s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1125-g20b0b551 min_server=v0.5.7-6000-1125-g20b0b551
go build -ldflags "-X main.version=v0.5.7-6000-1125-g20b0b551 -X mindfs/internal/deploy.Prefix=/mindfs" -o mindfs ./cli/cmd
```

`go version -m ./mindfs` 显示 `vcs.revision=20b0b5512b3b244a9b28934641e65acb73726c8c`、`vcs.modified=false`；二进制 SHA-256 `4c23d78419398c55527bc760e62701b72cdb62cd3fd8b3e4cea184bc85308c48`，UI manifest SHA-256 `4f116e652d181943f10b238d7d3206fc4ad80d787317bd4a884c645832a0944b`。`bash scripts/deploy-all.sh --list-targets` 退出 0，输出 `pc-wsl hasee-wsl fn pc hasee home`，仅列目标，不代表批准范围。未执行部署脚本实际流程。

### 新主干冲突：停止重集成

测试期间本地 main 前移到 `7ee139c32846d80808f3209852fc1c501335277a`，tree `95dd5547e65eb09e50e88dc18643e38d878ee4eb`；远端 main 仍为 `7f21022878d49f18aa4d9d3b97d676a9ddf6cc36`。从 `fc7d4bdb` 到新 main 有 152 个路径变化、4042 行新增、2612 行删除，涉及项目任务原生归属、历史登记及终态恢复。`git merge-tree --write-tree 20b0b551 main` 退出 1，产生两个冲突：`server/app/project_owner_evidence_test.go`（双方新增）和 `web/tests/css-entry-hub.test.mjs`（内容冲突）。此操作仅做模拟，未修改工作树。

新 main 的 `project_closeout_owner_evidence.go` 与 `project_closeout_owner_binding_test.go` 的 blob 分别为 `721a88dceedcfe7206a20b403da733530e387701` 和 `a55daf11aba628489b491b0e23451873c51d5b15`，与 #313 来源相同；#313 来源不是新 main 祖先。新 main 的工作台集成测试保留分页快照验证，但删除旧的冻结、切换、绑定、预检及撤销测试路径，并改用新归属模型和账户变更反例。新 main 的 CSS 测试已在 `f21bb240` 纳入同两行预期。简单选取旧候选或自动解决同名测试会覆盖一方的重要语义；在明确旧登记、撤权及新归属边界如何共同验证前，不能安全视为已重集成。新主干上的实现及门禁尚未复验，`20b0b551` 的构建和测试不能代表新主干。

**状态仍为 blocked。** 需要负责人对新归属模型下 #313 发布前独立复核与登记/撤权验证范围作出结论，并基于实时主干重新形成、固定和完整验证候选。原受测提交、报告历史和本报告提交均在本隔离分支；没有合入 main、推送、安装、分发或重启。

## 原生归属基线续接：2026-12-28

负责人明确以最新 main 原生项目归属为准，旧限时登记只作迁移输入，不恢复逐卡登记、预检、冻结或撤权接口；该决定不表示独立复核或现场验收通过。本续接隔离树为 `/home/xiaokubao/projects/mindfs/.worktree/task-317-native-review`，原隔离树和提交保留。开始时基线 `7ee139c32846d80808f3209852fc1c501335277a`、tree `95dd5547e65eb09e50e88dc18643e38d878ee4eb`；受测提交 `27953fd17d9616c5eb96dadf7a0121b6b39759ef`、tree `71a8d7e92ce9c0fe5ee0ecb46feae3b1e86aba49`、parent 即该基线。相对基线完整差异仅四文件：

```text
A docs/analysis/owner-evidence-317-release.md
A docs/analysis/project-router-owner-evidence-verification-tests.txt
A docs/analysis/project-router-owner-evidence-verification.md
M docs/upstream-customizations.yaml
```

两个 #313 原始验证文档和本报告按具体路径登记于 G-WTQ，未改产品代码或主干 CSS 测试。受测提交 server tree `b812df759f4f39e7ee2383bc0498a5e6e37e14ea`、web tree `3c4cdf1d418bac6b8971eaf9d1effc1e35cf2210`，均与基线相同。定向测试在提交前开始，执行期间仅新增上述文档与清单，server/web 对象未变；全量测试、构建在受测提交上运行。

来源 `55798cd62cfd9bc4e1d045dee15adc47c8f0f189` 到基线的目标三文件逐项对照：`server/internal/kanban/project_closeout_owner_evidence.go` blob 均为 `721a88dceedcfe7206a20b403da733530e387701`；`server/internal/kanban/project_closeout_owner_binding_test.go` 均为 `a55daf11aba628489b491b0e23451873c51d5b15`；`server/app/project_owner_evidence_test.go` 由 `a2eac7f067cf1a3e822fc25044407ed4364e864a` 改为 `0ee51a667b5543f8cf53ca9ff050829821a5d794`，保留双卡工具读取、分页与快照、错 Run 和错分支，改用原生归属并以换账户拒绝替代旧逐卡控制接口。受测提交这三 blob 与基线相同。#313 来源并非基线祖先；此处是对象及测试语义对照，不宣称全服务器树相同。新模型依赖原生项目上下文、当前账户与负责人索引、任务路由、Run 与工作树，旧表仅作迁移输入；具体边界由以下测试及缺口说明区分。

定向命令及非敏感结果原行（`GOMAXPROCS=3 go test -p=2 ./server/app ./server/internal/kanban -run '^(TestProjectOwnerEvidenceWorkspace|TestProjectOwnerEvidenceReadBinding|TestNativeProjectTasksNeedNoRegistration|TestNativeMigrationPreservesStopsAndReceipts|TestNativeRouteIsolation|TestNativeMigratedPauseAndTimedReceipt|TestNativeQueueDoesNotRestartStoppedTask|TestProjectRepairFactSurvivesRestart|TestTerminalScopeStartupReconcilesInterruptedCompletion|TestProjectRetiredEntryReplayAfterProcessingAndRestart)$' -count=1 -v`，exit 0）：

```text
--- PASS: TestProjectOwnerEvidenceWorkspace (2.95s)
ok  mindfs/server/app  3.333s
--- PASS: TestProjectOwnerEvidenceReadBinding (3.59s)
--- PASS: TestNativeProjectTasksNeedNoRegistration (0.09s)
--- PASS: TestNativeMigrationPreservesStopsAndReceipts (0.07s)
--- PASS: TestNativeRouteIsolation (0.10s)
--- PASS: TestNativeQueueDoesNotRestartStoppedTask (0.08s)
--- PASS: TestNativeMigratedPauseAndTimedReceipt (0.08s)
--- PASS: TestProjectRepairFactSurvivesRestart (0.07s)
--- PASS: TestProjectRetiredEntryReplayAfterProcessingAndRestart (0.24s)
--- PASS: TestTerminalScopeStartupReconcilesInterruptedCompletion (0.08s)
ok  mindfs/server/internal/kanban  4.656s
```

绑定子测试 workspace、wrong_account、wrong_owner、no_owner_proof、static_claim、timed_registration、delegated、delegated_mismatch、expired、revoked、unavailable、reissued、decision_changed、root_rebound、capability_lost 均通过。工具入口 fixture 覆盖当前账户和负责人、两任务各自的绑定树、连续分页至末页及重读 snapshot、错 Run、变更版本后的后续页、错分支及换账户后首页拒绝。原生迁移测试覆盖两次迁移保留显式停止、旧表后来反向改写不复活停止，路由测试覆盖跨项目和主上下文解绑，调度与恢复测试覆盖停止任务不重新准入、部分终态恢复及返修事实跨重启防重。这些是隔离库结果；停止事实与读取资格分别判断。

仍需补证：旧有效任务迁移后在当前身份下经真实 `owner_evidence` 工具连续读取；显式撤销或解绑、负责人变化以及跨项目/错根/身份变化发生在分页之间时，工具后续页确实拒绝且无内容；以及旧版本对迁移后数据库的实际回退演练。现有账户变化首页、路由级隔离及重复迁移不等于这些端到端证据。`docs/plans/2026-12-28-project-router-task-management.md` 明确要求先记录迁移前基线，旧版不得自动恢复逐卡发权或重派已生效动作，版本不兼容先停止对应派发并对账；该回退演练尚未完成，不通过删除历史数据回退。

受测提交验证结果：

```text
GOMAXPROCS=3 go test -p=2 -timeout=25m ./...  # exit 1
--- FAIL: TestProjectToolPersistentHistory (0.55s)
    project_tool_progress_persistent_test.go:57: live: []api.projectToolCall(nil)
FAIL    mindfs/server/internal/api  112.840s
ok      mindfs/server/internal/kanban  435.378s
FAIL

GOMAXPROCS=2 go test -p=1 ./server/internal/api -run '^TestProjectToolPersistentHistory$' -count=1  # exit 0
ok      mindfs/server/internal/api  2.119s

(cd web && npm test -- --maxWorkers=1 --minWorkers=1)  # exit 0
 Test Files  413 passed | 5 skipped (418)
      Tests  1662 passed | 6 skipped (1668)

(cd web && ./node_modules/.bin/tsc --noEmit -p tsconfig.json)  # exit 0
(cd web && ./node_modules/.bin/vitest run tests/css-entry-hub.test.mjs tests/session-bottom-bar.test.mjs tests/task-icons-inventory.test.mjs --maxWorkers=1 --minWorkers=1)  # exit 0
 Test Files  3 passed (3)
      Tests  18 passed (18)

go run ./scripts/check-upstream  # exit 0
✓ 全部通过：5006 个 delta 文件被 667 组完整覆盖
```

单项复跑通过不能替代失败的全量门禁。旧基线 CSS、会话栏超时和图标清单失败在新候选定向复测通过。构建使用 `GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build`，exit 0：

```text
✓ built in 57.98s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1148-g27953fd1 min_server=v0.5.7-6000-1148-g27953fd1
```

`go version -m ./mindfs` 输出 `vcs.revision=27953fd17d9616c5eb96dadf7a0121b6b39759ef` 和 `vcs.modified=false`；二进制 SHA-256 `aeba65fe8dc6614a8b1135ff060bb4028dfb9d9a9228cdcd4836f6a5646a9ade`，UI manifest SHA-256 `cbc05ba95bce02c313426db41f5fe9d4305732f277ca9d33e9baad351fb26c3f`。无副作用的 `bash scripts/deploy-all.sh --list-targets` 输出 `pc-wsl hasee-wsl fn pc hasee home`，未确定为获授权的精确发布范围。开始时未见 deploy-all 进程，主根仍有原七个 Web 修改；发布前须重新查并发、回执、会话和实际目标。

验证期间 main 前移到 `5899d931f356f18efec50d9ab7f7a78c74a0c61e`，tree `29b48a0cf7767e5de5176e816038b11dc645017f`，parent 为 `7ee139c3`。变更 10 路径、125 行新增和 8 行删除：`docs/upstream-customizations.yaml`、`web/src/components/common/ScrollToBottomButton.tsx`、`web/src/components/session/SessionViewer.tsx`、`SessionViewerFloatingControls.tsx`、`useSessionTimelineVirtualizer.ts`、`useUserMessageSummaries.ts`、`web/src/i18n/locales/en-US-sessions.ts`、`zh-CN-sessions.ts`、`web/tests/fixtures/scroll-gesture.tsx`、`web/tests/scroll-gesture-browser.py`。该提交加入会话浮动按钮上拖手势；上述测试和构建不代表它。

**状态 blocked，未就绪供发布复核。** 全量 Go 门禁失败，读取与回退证据缺口未闭合，受测提交已落后 main。报告提交之后仅本文件变化，不把报告提交当构建版本。未写 main、推送、安装、分发、重启或访问生产库；不以 fixture 代替 #300、#304、#313 现场验收。

## 2026-12-28 原生归属与回退复核

**发布 blocked，保留回退再升级的失败用例。** 本节为最新结果，前文保留各次观察时点。独立复核尚未放行。

当前 Run 目录 `/home/xiaokubao/projects/mindfs/.worktree/task-317-f26b9ff9` 在干净状态从 main 新建 `task-317-reviewed-native`。旧同名分支 `task-317-f26b9ff9` 仍在 29c4f898，另一隔离分支 task-317-native-review 仍在 2ec57c1e。仅移植 27953fd1、2ec57c1e 的文档和登记，未合并旧分支。复核请按 SHA 取对象，按旧分支名取不到本次结果。

| 对象 | SHA | tree |
|---|---|---|
| 运行及远端观察点 | 7f21022878d49f18aa4d9d3b97d676a9ddf6cc36 | 128b806b2c70e7b563e040ff2d685f2d57dc87d0 |
| 已提交 main | 5899d931f356f18efec50d9ab7f7a78c74a0c61e | 29b48a0cf7767e5de5176e816038b11dc645017f |
| 受测候选 | 4c756679fa9c01dfae1b37c87f343f196a6bc97a | d11a088592993902b99a60e31926da128fbdda59 |

`git diff --stat 5899d931 4c756679` 为 5 files changed, 768 insertions(+)。三份文档、清单及工作台测试是完整差异。候选 server tree 为 a9a63bd87e316f2184e9abe566dd5f9308ebff4a，web 为 84a522768c1790d2fef78027f5a19bc0801d86b3。相对上一节基线，main 仅加入已列出的十路径手势变化。#313 原始报告和测试记录与 55798cd6 的 blob 分别同为 926d4e75eef29f14edc70a238f396ec86a6f53d5 和 4414a0e445e95f3d42530f7992ad2a4b35108088。核心实现与绑定测试仍是上一节的 721a88dc、a55daf11。工作台测试由 0ee51a66 变为 124532ac847b20b475f674157d85a3e827cac6e3。原路径已登记，清单只增加三条具体文档路径。

### 工具读取

保留原生工作台，另以临时库构造两张旧限时登记卡，旧账户与当前账户不同。重建路由时要求代次 7 和当前资格，校验真实绑定的 project_inspect 工具连续读取双卡、末页快照和重读隔离。页间分别换当前账户、改本地 owner 记录、使任务上下文键失配、改项目、改根实例。前两项要求错误且无输出，后三项依 project_observation.go 的作用域查询要求仅有 view、state=not_found、project_id、root_id、as_of。初次误按全部返回 Go 错误测试，后三项返回 147 字节，核实协议后逐字段断言，不接受正文、快照或游标。每次还原后重新读完并比快照。旧撤销和冻结由停止及调度测试独立验证。

```text
GOMAXPROCS=3 go test -p=2 -count=1 -v ./server/app ./server/internal/kanban -run '^Test(ProjectOwnerEvidence.*|NativeMigrationPreservesStopsAndReceipts|NativeMigratedPauseAndTimedReceipt|NativeQueueDoesNotRestartStoppedTask|ProjectRepairFactSurvivesRestart|ProjectRetiredEntryReplayAfterProcessingAndRestart|TerminalScopeStartupReconcilesInterruptedCompletion)$'  # exit 0
--- PASS: TestProjectOwnerEvidenceWorkspace (4.19s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/account (0.06s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/owner (0.11s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/unbound (0.06s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/project (0.07s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/root (0.06s)
--- PASS: TestProjectOwnerEvidenceMigrated (4.12s)
    --- PASS: TestProjectOwnerEvidenceMigrated/account (0.10s)
    --- PASS: TestProjectOwnerEvidenceMigrated/owner (0.07s)
    --- PASS: TestProjectOwnerEvidenceMigrated/unbound (0.06s)
    --- PASS: TestProjectOwnerEvidenceMigrated/project (0.06s)
    --- PASS: TestProjectOwnerEvidenceMigrated/root (0.10s)
ok  	mindfs/server/app	8.740s
--- PASS: TestProjectOwnerEvidenceReadBinding (11.73s)
--- PASS: TestNativeMigrationPreservesStopsAndReceipts (0.38s)
--- PASS: TestNativeQueueDoesNotRestartStoppedTask (0.29s)
--- PASS: TestNativeMigratedPauseAndTimedReceipt (0.35s)
--- PASS: TestProjectRepairFactSurvivesRestart (0.31s)
--- PASS: TestProjectRetiredEntryReplayAfterProcessingAndRestart (0.81s)
--- PASS: TestTerminalScopeStartupReconcilesInterruptedCompletion (0.27s)
ok  	mindfs/server/internal/kanban	14.527s
```

### 旧库回退与再升级

旧版为 7f210228。新端使用本次 main 的 kanban 包，与 4c756679 的该包无差异。演练在独立进程调用真实 NewTaskStore 和项目迁移、动作提交器。合成库仅含所需旧路由、登记与独立的动作防重样本。外部执行端为 lcSubmitFakeExecutor，无网络和真实派发。初版执行器重开丢失内存证据，首次升级 processed=false、executions=0。改用新目录并持久保存首次假执行回执，后续仅供 Lookup 查询。四次命令均退出 0，另对退役触发器做独立断言，退出 1。

```text
phase=seed routes=2 trigger=1 processed=true run=run-fake-1 executions=1
phase=up routes=2 trigger=0 processed=true run=run-fake-1 executions=0
phase=back routes=2 trigger=1 processed=true run=run-fake-1 executions=0
phase=again routes=2 trigger=1 processed=true run=run-fake-1 executions=0
[('task-a', 'active', 7, 77), ('task-b', 'frozen', 7, 77)]
AssertionError: retired trigger still present after re-upgrade
```

首次升级按 project_native.go 移除旧归档触发器。旧版访问登记表时 ensurePilotRegistration 重建它。再次升级时 ensureNativeTaskRoutes 发现视图已存在而提前返回，旧触发器仍可在归档时写旧登记表。该结果违反首次升级测试检查的触发器清理条件。未观察到撤销恢复、原动作重派或真实权限变化。需要复核该回退路径的兼容性，未改产品逻辑。演练只覆盖存储层和提交器，不能证明整套旧服务在新库上启动安全。

本机临时路径 /var/tmp/317check.cfbU4tMh。SHA-256 如下，重新生成库的时间戳可能不同。

```text
seed  dc28643ba38c9cb528807520f8c6ba11eb5eb8d05c0ee2e2d5d0aa9dbc146fa6
up    ccd024895cecfc1ccfc84abedae0c4671f41e4bd82e1a19a758fe0786f5e8f57
back  01f94427196ce2fc6be867426c06546f2829f5c4f702e318a7b73517bd7705cd
again 01f94427196ce2fc6be867426c06546f2829f5c4f702e318a7b73517bd7705cd
receipt.json 4df1381640744eaa995ea95c1ca5899f4674c72f27b824c479bcfcfb2943d562
old2.test 35d053d6a613f46ebc0ea7a513946a98b4c794306b1509c9ea985a989def67e4
new2.test 28a5d1405ddf48847f00e02feab9f9caa1c6b408a69f18792284c613e195b1ed
rehearsal_test.go 1bea2bb8d6fdf2801e91bf676dd8fa10c80b1e6707a6739724b790301d4a2ba2
```

复现时在受测树根目录执行。把后附 Go 用例保存到旧源码目录的 server/internal/kanban/rehearsal_test.go。新端只通过 overlay 编译同一用例。旧源码分两次导出，补齐本地 SDK 依赖。

```bash
set -e
d=$(mktemp -d /var/tmp/317check.XXXXXXXX)
git archive 7f210228 server internal go.mod go.sum | tar -x -C "$d"
git archive 7f210228 third_party | tar -x -C "$d"
# 在此保存下方 Go 代码
printf '{"Replace":{"%s/server/internal/kanban/rehearsal_test.go":"%s/server/internal/kanban/rehearsal_test.go"}}' "$PWD" "$d" > "$d/overlay.json"
GOPROXY=off GOMAXPROCS=2 go -C "$d" test -c -o "$d/old2.test" ./server/internal/kanban
GOPROXY=off GOMAXPROCS=2 go test -overlay="$d/overlay.json" -c -o "$d/new2.test" ./server/internal/kanban
for phase in seed up back again
do
  bin=new2
  if [[ $phase == seed || $phase == back ]]; then bin=old2; fi
  ROUND_DIR="$d/db2" ROUND_PHASE="$phase" "$d/$bin.test" -test.run '^Test317RoundTrip$' -test.v
done
python3 - "$d/db2" <<'CHECK'
import pathlib, sqlite3, sys
path=next(pathlib.Path(sys.argv[1]).glob('*/*.db'))
db=sqlite3.connect(path.as_uri()+'?mode=ro',uri=True)
print(db.execute("select task_id,phase,generation,receipt_revision from project_task_routes order by task_id").fetchall())
assert not db.execute("select 1 from sqlite_master where type='trigger' and name='project_pilot_release_on_archive'").fetchone(), "retired trigger still present after re-upgrade"
CHECK
```

<details>
<summary>合成库往返用例</summary>

```go
package kanban

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func Test317RoundTrip(t *testing.T) {
	dir := os.Getenv("ROUND_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("missing synthetic directory")
	}
	t.Setenv(TestDBTemplateEnv, "")
	s := lcOpenGapStore(t, dir)
	db := s.db
	ctx := t.Context()
	must := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	phase := os.Getenv("ROUND_PHASE")
	must(ensureProjectContextSchema(ctx, db))
	if phase == "seed" || phase == "back" {
		must(ensureProjectCutoverSchema(ctx, db))
		must(ensurePilotRegistration(ctx, db))
	}
	if phase == "seed" {
		_, e := db.Exec(`INSERT INTO project_owners VALUES('p','owner','n','root-gap','inst',1,1,'2026-12-28T00:00:00Z');
 INSERT INTO project_contexts SELECT 'p',k,'owner','n','root-gap','inst',1,id,'s'||id,'2026-12-28T00:00:00Z','2026-12-28T00:00:00Z' FROM (SELECT 'project-main' k,'' id UNION ALL SELECT 'task-task-a','task-a' UNION ALL SELECT 'task-task-b','task-b');
 INSERT INTO project_task_cutover SELECT root_id,task_id,project_id,context_key,owner_id,node_id,root_instance,revision,task_id,session_key,'project','active',7,created_at,updated_at FROM project_contexts WHERE task_id<>'';
 INSERT INTO project_pilot_registration(root_id,actor_id,project_id,root_instance,task_id,binding_revision,generation,expires_ns,owner_revision,revoked) SELECT root_id,'old',project_id,root_instance,task_id,binding_revision,generation,0,77,task_id='task-b' FROM project_task_cutover`)
		must(e)
	}
	var n int
	q := "SELECT count(*) FROM project_pilot_registration WHERE generation=7 AND owner_revision=77 AND revoked=(task_id='task-b')"
	if phase == "up" || phase == "again" {
		q = "SELECT count(*) FROM project_task_routes WHERE generation=7 AND receipt_revision=77 AND phase=CASE task_id WHEN 'task-b' THEN 'frozen' ELSE 'active' END"
	}
	must(db.QueryRow(q).Scan(&n))
	if n != 2 {
		t.Fatalf("route facts %d", n)
	}
	var trigger int
	must(db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='project_pilot_release_on_archive'").Scan(&trigger))
	ex := newLCSubmitFakeExecutor()
	ex.setReceiptState(ProjectActionExecutionProcessed)
	file := filepath.Join(dir, "receipt.json")
	if phase != "seed" {
		b, e := os.ReadFile(file)
		must(e)
		must(json.Unmarshal(b, &ex.evidence))
	}
	res, e := NewProjectActionSubmitter(s, ex).Submit(ctx, lcSubmitRequest("dec-a", 0, "task-a", "graph-a"), ProjectActionSubmitOptions{Gate: lcSubmitAllowGate()})
	must(e)
	if phase == "seed" {
		b, e := json.Marshal(ex.evidence)
		must(e)
		must(os.WriteFile(file, b, 0600))
	}
	t.Logf("phase=%s routes=%d trigger=%d processed=%v run=%s executions=%d", phase, n, trigger, res.Processed, res.RunID, ex.executeCount())
	if !res.Processed || res.RunID != "run-fake-1" || ex.executeCount() != map[string]int{"seed": 1}[phase] {
		t.Fatal("receipt mismatch")
	}
}
```

</details>

### 固定候选门禁

```text
TMPDIR=/dev/shm GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./...  # exit 0
--- PASS: TestProjectToolPersistentHistory (0.46s)
ok  	mindfs/server/internal/kanban	303.321s

npm --prefix web test -- --maxWorkers=1 --minWorkers=1  # exit 0
 Test Files  413 passed | 5 skipped (418)
      Tests  1662 passed | 6 skipped (1668)
 ✓ tests/session-bottom-bar.test.mjs (13 tests) 6036ms
 ✓ tests/css-entry-hub.test.mjs (4 tests) 349ms
 ✓ tests/task-icons-inventory.test.mjs (1 test) 6ms

# web 目录，均 exit 0，无输出
python3 tests/scroll-gesture-browser.py
./node_modules/.bin/tsc --noEmit -p tsconfig.json

go run ./scripts/check-upstream  # exit 0
✓ 全部通过：5008 个 delta 文件被 668 组完整覆盖
```

Go JSON 汇总为 56 包通过，11 个无测试包，含子测试 8612 项通过，16 项跳过。手势检查使用 320、1024 两种宽度，验证点击、上拖和键盘。跳过项如下。

```text
mindfs/server/app TestResolveNodeIdentityWorkerFallback
mindfs/server/internal/agent TestRealAgentInteraction
mindfs/server/app TestSessionLinkWorkerCLI
mindfs/server/app TestSessionLinkRegisteredSenderCLI
mindfs/server/internal/agent/claude TestGuidanceRealClaudeAdapterIsolated
mindfs/server/internal/agent/claude TestLiveAskUserQuestion
mindfs/server/internal/agent/claude TestReplayRealTranscriptOpenTail
mindfs/server/internal/agent/codex TestForkCodexThreadLive
mindfs/server/internal/agent/codex TestChatSteerRealCodexIsolated
mindfs/server/internal/agent/codex TestRethreadCodexResumeOnProviderMismatchLive
mindfs/server/internal/agent/conformance TestLiveHarnessConformance
mindfs/server/internal/agent/proxy TestAgyGatewayEndToEnd
mindfs/server/internal/agent/proxy TestCodexProviderSwitchItemIDsLive
mindfs/server/internal/api/usecase TestSessionNameRunnerRealAgent
mindfs/server/internal/api TestTaskCodexRouterProviderSmoke
mindfs/server/internal/kanban TestProjectRegisteredWorktree
 ↓ tests/e2e-message-behavior.test.mjs (1 test | 1 skipped)
 ↓ tests/e2e-pending-indicators.test.mjs (2 tests | 2 skipped)
 ↓ tests/e2e-pending-signal.test.mjs (1 test | 1 skipped)
 ↓ tests/e2e-stream-ownership.test.mjs (1 test | 1 skipped)
 ↓ tests/multi-node-root-routing.test.mjs (1 test | 1 skipped)
```

冷开库测试每次启动两次并发调用，GetRoot 延迟 250 ms。service_state_moves.go 的 taskStore 串行开库并缓存。project_tool_history.go 的 StartProjectTool 在开库后才开始 200 ms 写预算，project_tool_progress.go 在写失败后仍调用 handler，snapshot 的 200 ms 读取失败返回空集合。测试第 57 行只看到空结果，不能确定是写失败还是读取超时。以下同一命令先与全量并行，再在本卡其他测试结束后执行。观察到的一分钟负载约 14.7 与 7.2，未复现上次失败，保留原断言。

```text
GOMAXPROCS=2 go test -count=3 -p=1 -run '^TestProjectToolPersistentHistory$' -v ./server/internal/api
cold exit 0
--- PASS: TestProjectToolPersistentHistory (2.87s)
--- PASS: TestProjectToolPersistentHistory (3.56s)
--- PASS: TestProjectToolPersistentHistory (4.04s)
ok  	mindfs/server/internal/api	10.880s
idle exit 0
--- PASS: TestProjectToolPersistentHistory (2.53s)
--- PASS: TestProjectToolPersistentHistory (2.88s)
--- PASS: TestProjectToolPersistentHistory (2.80s)
ok  	mindfs/server/internal/api	8.619s
```

### 主干与构建版本

主干由其他写者前移到 e57604af7a33f36f97d802a74f5440a4c51b9035，tree cb8f788bceb62451d59e3c846383d293f94b3b59。初查主根 6 个文件未提交，期间增至 19 个，末查主根干净。git ls-remote origin refs/heads/main 仍返回 7f21022878d49f18aa4d9d3b97d676a9ddf6cc36。增量为阅读位置恢复及跨页手势，20 files changed, 578 insertions(+), 308 deletions(-)。server 无变化，以上前端、清单和构建结果不覆盖这批变化。

```text
M	docs/upstream-customizations.yaml
M	web/src/components/common/ScrollToBottomButton.tsx
M	web/src/components/session/SessionViewer.tsx
M	web/src/components/session/SessionViewerTimeline.tsx
A	web/src/components/session/readingAnchor.ts
M	web/src/components/session/sessionViewerTypes.ts
M	web/src/components/session/useSessionTimelineVirtualizer.ts
M	web/src/components/session/useSessionViewerScroll.ts
M	web/src/components/session/useSessionWindowing.ts
M	web/src/components/session/useTargetSeqScroll.ts
M	web/src/components/session/useUserMessageSummaries.ts
M	web/src/components/task/ProjectWorkspace.tsx
M	web/src/i18n/locales/en-US-sessions.ts
M	web/src/i18n/locales/zh-CN-sessions.ts
M	web/tests/fixtures/scroll-gesture.tsx
M	web/tests/project-chat-progress.test.ts
A	web/tests/reading-browser.py
M	web/tests/scroll-gesture-browser.py
M	web/tests/session-virtualization.tsx
M	web/tests/session-window.test.mjs
```

首次 GOMAXPROCS=2 make build 退出 0，版本字符串指向 4c756679，go version -m 却显示 vcs.revision=e57604af7a33f36f97d802a74f5440a4c51b9035。该二进制 SHA-256 f6f2f072961fe14fc72f87d2f3079a332915ce9dc6f14f064200029d290b1bec，排除使用。复建显式绑定当前 worktree。

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build  # exit 0
✓ built in 45.95s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1151-g4c756679 min_server=v0.5.7-6000-1151-g4c756679
go version -m ./mindfs
build	vcs.revision=4c756679fa9c01dfae1b37c87f343f196a6bc97a
build	vcs.modified=false
sha256sum mindfs web/dist/ui-manifest.json
9ab10aa9264470dc0174bcff7ca51021722f2e43c0f13f9178dc0634dab48f00  mindfs
3352fe6e0081b7457ad779325f55d793f65bf56ad9a1cc15676e0c2337f3d16a  web/dist/ui-manifest.json
```

本次仅隔离验证。启动未见 deploy-all 进程。用户服务 active，PID 21732，/proc/21732/exe 指向 /home/xiaokubao/.local/bin/mindfs，运行 revision 为 7f210228，vcs.modified=false。bash scripts/deploy-all.sh --list-targets 返回 pc-wsl hasee-wsl fn pc hasee home。脚本默认清单不能单独证明本次允许重启的服务范围。未写 main、推送、安装、分发、重启或操作生产库。后续由负责人复核触发器残留、版本漂移与登记分支差异，实际发布前须再核服务归属、并发、会话、回执、目标与回退条件。#300、#304、#313 现场读取仍待实际生效后由负责人核验。
