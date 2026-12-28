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

## 再升级修复与原登记分支复核

**本次结论以本节为准。** 2026-12-28，发布 blocked，Web 全量未通过，等待独立复核。上一节记录的触发器残留已在本轮合成库往返中修复。真实受阻卡仍待版本生效后由负责人核验。

### 复核对象

登记目录 `/home/xiaokubao/projects/mindfs/.worktree/task-317-f26b9ff9` 启动时干净，未见进行中的测试、合并或 deploy-all。原工作树签出 task-317-reviewed-native，报告 61ee4168c984601692c20e447c373de317a3c114 仍保存在该分支。先 git switch task-317-f26b9ff9，再 git merge --no-commit --no-ff e57604af。两处冲突分别采用主干 CSS 全量断言和 61ee4168 已验证的工作台测试。恢复同一版历史报告，blob 76110f67b205b4804d7b9d81187743f1005a3ba4。合并只发生在本卡原分支，未修改登记信息。主根起始干净，远端 main 为 7f21022878d49f18aa4d9d3b97d676a9ddf6cc36。

| 对象 | 提交 | tree |
|---|---|---|
| 原登记分支起点 | 29c4f898b146aa0aeae5993475a66e0e5677fe0b | 2c94548b3334676446c03db35e7dcaec5e939138 |
| main 基线 | e57604af7a33f36f97d802a74f5440a4c51b9035 | cb8f788bceb62451d59e3c846383d293f94b3b59 |
| 合并，父提交依次为上述两项 | dc2c98398aea875d0f19b282cce10ca5569ca1d8 | ee2dc414df99b1b269badaf452a0d0731e040d4d |
| 初版 | cc0135ad984b67e0254f2897204b9e41c90226d5 | d6b76b9afa08a2b6e9e6fcd80567200cff0b5db7 |
| 最终受测候选 | ef8e854aafb205ce870eed5bb3f6cd1af8d6356f | 23f28fbae002fd43e5e97abeffe9e58857ddc19f |

两个起点的 git merge-base --is-ancestor 检查均退出 0。候选 server tree 为 42cf0bcdbd9ea98891d31f61e8c0921af5f34833，Web 与基线同为 b319fa9dadb20a0ecec5fdb53b6a7ca18e4337ca。以下是候选相对基线的完整净差异。测试与实现已由 G-WUV 文件清单、测试和锚点覆盖。报告单独提交，复核时用 git show -s --format='%H %T %P' HEAD 可取报告提交、树和受测父提交。

```text
git diff --name-status e57604af ef8e854a
A	docs/analysis/owner-evidence-317-release.md
A	docs/analysis/project-router-owner-evidence-verification-tests.txt
A	docs/analysis/project-router-owner-evidence-verification.md
M	docs/upstream-customizations.yaml
M	server/app/project_owner_evidence_test.go
M	server/internal/kanban/project_native.go
M	server/internal/kanban/project_native_test.go
7 files changed, 1099 insertions(+), 6 deletions(-)
```

### 触发器回归

先扩展 TestNativeMigrationPreservesStopsAndReceipts，第一次升级保留原清理断言，随后模拟旧版登记初始化，确认触发器重建，再次升级并重复打开。反转旧表标志后仍检查原代次、回执和停止状态。归档断言使用已成功的合成任务。修复在同一条只读查询中检查路由与触发器。路由已存在时仅在发现触发器并确认视图有原生 receipt_revision 字段时清理，直接返回，不重导入旧行。首次升级仍在原事务清理。

```text
GOMAXPROCS=3 go test -count=1 -run '^TestNativeMigrationPreservesStopsAndReceipts$' -v ./server/internal/kanban
# 修复前 exit 1
=== RUN   TestNativeMigrationPreservesStopsAndReceipts
    project_native_test.go:76: old trigger after pass 1: <nil> count=1
--- FAIL: TestNativeMigrationPreservesStopsAndReceipts (0.07s)
FAIL
FAIL	mindfs/server/internal/kanban	0.276s
FAIL
# 初版 cc0135ad 对应工作区 exit 0
=== RUN   TestNativeMigrationPreservesStopsAndReceipts
--- PASS: TestNativeMigrationPreservesStopsAndReceipts (0.10s)
PASS
ok  	mindfs/server/internal/kanban	0.334s

GOMAXPROCS=2 go test -p=1 -count=1 -v ./server/app ./server/internal/kanban -run '^Test(ProjectOwnerEvidence.*|NativeMigrationPreservesStopsAndReceipts|NativeMigratedPauseAndTimedReceipt|NativeQueueDoesNotRestartStoppedTask|ProjectRepairFactSurvivesRestart|ProjectRetiredEntryReplayAfterProcessingAndRestart|TerminalScopeStartupReconcilesInterruptedCompletion)$'  # exit 0
--- PASS: TestProjectOwnerEvidenceWorkspace (4.91s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/account (0.05s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/owner (0.06s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/unbound (0.07s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/project (0.08s)
    --- PASS: TestProjectOwnerEvidenceWorkspace/root (0.10s)
--- PASS: TestProjectOwnerEvidenceMigrated (4.44s)
    --- PASS: TestProjectOwnerEvidenceMigrated/account (0.08s)
    --- PASS: TestProjectOwnerEvidenceMigrated/owner (0.07s)
    --- PASS: TestProjectOwnerEvidenceMigrated/unbound (0.07s)
    --- PASS: TestProjectOwnerEvidenceMigrated/project (0.06s)
    --- PASS: TestProjectOwnerEvidenceMigrated/root (0.09s)
ok  	mindfs/server/app	9.660s
--- PASS: TestProjectOwnerEvidenceReadBinding (4.25s)
--- PASS: TestNativeMigrationPreservesStopsAndReceipts (0.10s)
--- PASS: TestNativeQueueDoesNotRestartStoppedTask (0.10s)
--- PASS: TestNativeMigratedPauseAndTimedReceipt (0.09s)
--- PASS: TestProjectRepairFactSurvivesRestart (0.09s)
--- PASS: TestProjectRetiredEntryReplayAfterProcessingAndRestart (0.38s)
--- PASS: TestTerminalScopeStartupReconcilesInterruptedCompletion (0.11s)
ok  	mindfs/server/internal/kanban	5.367s
```

初版在 TMPDIR=/dev/shm GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./... 下退出 1。有两处失败。

- TestLCProjectReadMandate/换绑后旧绑定拒绝、新绑定需新签发 在 testing.go:1464 临时目录清理时报 directory not empty。TMPDIR=/dev/shm GOMAXPROCS=2 go test -p=1 -count=3 -run '^TestLCProjectReadMandate$/^换绑后旧绑定拒绝、新绑定需新签发$' -v ./server/app 退出 0，未查明清理竞争来源。
- TestProjectRouterMultitaskArchive 在 project_router_multitask_test.go:374 报 archived registration。历史夹具在 project_registration_history_test.go 以旧表投影创建同名视图，仍需要旧触发器。初版仅按视图名和触发器存在清理，误伤历史投影。最终版只在两者都存在时查询视图列，确认原生回执字段。已就绪且无旧触发器时只查询 sqlite_master，不执行 DDL。两个回归共同验证历史投影和原生视图。

### 最终候选四阶段合成库

沿用前节 7f210228 的 old2.test，执行前复核 SHA-256 与前节一致。新端在受测工作树使用 Go overlay，测试源沿用前节用例，在 import 加 time，并在函数结束前加下列断言。对新合成库分别启动四个独立测试进程，执行器只查本次保存的假回执。旧端初始化会重建旧触发器，故旧版回读包含架构写入。旧版持续业务写入、混跑与生产回滚安全性均不由本演练确立。

```go

	if trigger != map[string]int{"seed": 1, "back": 1}[phase] {
		t.Fatal("wrong trigger count")
	}
	if phase == "again" {
		_, e := s.CreateTask(ctx, Task{ID: "task-a", RootID: "root-gap", Status: StatusSuccess}, TaskEvent{ID: "evt-a", TaskID: "task-a", Type: "created", CreatedAt: time.Now().UTC()})
		must(e)
		card, e := s.SetTaskArchived(ctx, "task-a", true)
		must(e)
		var revoked int
		must(db.QueryRow("SELECT revoked FROM project_pilot_registration WHERE task_id='task-a' AND root_id='root-gap'").Scan(&revoked))
		if card.ArchivedAt == "" || revoked != 0 {
			t.Fatal("archive touched registration")
		}
		t.Logf("archived=true legacy_revoked=%d", revoked)
	}
```

本次目录 d=/var/tmp/317fix.bb7Cf2NI。按前节生成 overlay.json，替换目标为 $d/round.go。四条命令均退出 0。每阶段检查两条路由，旧端核对代次 7、owner_revision 77 和撤销位，新端核对代次 7、receipt_revision 77 及 active/frozen。再次升级后通过 SetTaskArchived 归档，验证旧表未撤权。

```text
GOPROXY=off GOMAXPROCS=2 go test -overlay="$d/overlay.json" -c -o "$d/final.test" ./server/internal/kanban
ROUND_DIR="$d/finaldb" ROUND_PHASE=seed /var/tmp/317check.cfbU4tMh/old2.test -test.run '^Test317RoundTrip$' -test.v
phase=seed routes=2 trigger=1 processed=true run=run-fake-1 executions=1
ROUND_DIR="$d/finaldb" ROUND_PHASE=up "$d/final.test" -test.run '^Test317RoundTrip$' -test.v
phase=up routes=2 trigger=0 processed=true run=run-fake-1 executions=0
ROUND_DIR="$d/finaldb" ROUND_PHASE=back /var/tmp/317check.cfbU4tMh/old2.test -test.run '^Test317RoundTrip$' -test.v
phase=back routes=2 trigger=1 processed=true run=run-fake-1 executions=0
ROUND_DIR="$d/finaldb" ROUND_PHASE=again "$d/final.test" -test.run '^Test317RoundTrip$' -test.v
phase=again routes=2 trigger=0 processed=true run=run-fake-1 executions=0
archived=true legacy_revoked=0

SHA-256
round.go 94dc5875054f29d82bcc728df1bbf76ede0d28a19e4683b9aeb1e2a55439537c
final.test 686a897f3939e079da62e972bf14ff8fe77f86f8396cd17de0190c3574c9ae1a
seed 6fb41c60429b809a70c100fab422ade8f2379eaf3bc6c679cfc1f8873a2fd2ff
up a7c65abc9eae890a24b1ef866cbab0c5885a38130c51fc1ecabe465cdbb32bc8
back f7004df6c7aec93a54c82d9e197126b41bbaa6272eee8b6d3d8e8a9469b844a3
again 91f06f6f4a87921c3a72c93df2de79282d0b2f45a0e3dd3969ddd17364dcaadb
```

### 最终固定提交 ef8e854a 的门禁

Go 全量未使用测试缓存。56 个包通过，11 个无测试包，含子测试 8612 项通过、16 项跳过。初版失败的两项均通过。

```text
TMPDIR=/dev/shm GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./...  # exit 0
--- PASS: TestProjectOwnerEvidenceWorkspace/account (0.09s)
--- PASS: TestProjectOwnerEvidenceWorkspace/owner (0.09s)
--- PASS: TestProjectOwnerEvidenceWorkspace/unbound (0.09s)
--- PASS: TestProjectOwnerEvidenceWorkspace/project (0.10s)
--- PASS: TestProjectOwnerEvidenceWorkspace/root (0.30s)
--- PASS: TestProjectOwnerEvidenceWorkspace (6.88s)
--- PASS: TestProjectOwnerEvidenceMigrated/account (0.11s)
--- PASS: TestProjectOwnerEvidenceMigrated/owner (0.16s)
--- PASS: TestProjectOwnerEvidenceMigrated/unbound (0.12s)
--- PASS: TestProjectOwnerEvidenceMigrated/project (0.09s)
--- PASS: TestProjectOwnerEvidenceMigrated/root (0.10s)
--- PASS: TestProjectOwnerEvidenceMigrated (7.27s)
--- PASS: TestLCProjectReadMandate (1.13s)
--- PASS: TestProjectToolPersistentHistory (0.48s)
--- PASS: TestProjectOwnerEvidenceReadBinding/workspace (0.28s)
--- PASS: TestProjectOwnerEvidenceReadBinding/wrong_account (0.24s)
--- PASS: TestProjectOwnerEvidenceReadBinding/wrong_owner (0.19s)
--- PASS: TestProjectOwnerEvidenceReadBinding/no_owner_proof (0.26s)
--- PASS: TestProjectOwnerEvidenceReadBinding/static_claim (0.28s)
--- PASS: TestProjectOwnerEvidenceReadBinding/timed_registration (0.38s)
--- PASS: TestProjectOwnerEvidenceReadBinding/delegated (0.40s)
--- PASS: TestProjectOwnerEvidenceReadBinding/delegated_mismatch (0.31s)
--- PASS: TestProjectOwnerEvidenceReadBinding/expired (0.23s)
--- PASS: TestProjectOwnerEvidenceReadBinding/revoked (0.24s)
--- PASS: TestProjectOwnerEvidenceReadBinding/unavailable (0.29s)
--- PASS: TestProjectOwnerEvidenceReadBinding/reissued (0.21s)
--- PASS: TestProjectOwnerEvidenceReadBinding/decision_changed (0.24s)
--- PASS: TestProjectOwnerEvidenceReadBinding/root_rebound (0.32s)
--- PASS: TestProjectOwnerEvidenceReadBinding/capability_lost (0.24s)
--- PASS: TestProjectOwnerEvidenceReadBinding (4.11s)
--- PASS: TestNativeMigrationPreservesStopsAndReceipts (0.05s)
--- PASS: TestProjectRouterMultitaskArchive (0.38s)

# Go skip
mindfs/server/internal/agent TestRealAgentInteraction
mindfs/server/internal/agent/claude TestGuidanceRealClaudeAdapterIsolated
mindfs/server/app TestResolveNodeIdentityWorkerFallback
mindfs/server/internal/agent/claude TestLiveAskUserQuestion
mindfs/server/internal/agent/claude TestReplayRealTranscriptOpenTail
mindfs/server/internal/agent/codex TestForkCodexThreadLive
mindfs/server/internal/agent/codex TestChatSteerRealCodexIsolated
mindfs/server/internal/agent/codex TestRethreadCodexResumeOnProviderMismatchLive
mindfs/server/internal/agent/conformance TestLiveHarnessConformance
mindfs/server/internal/agent/proxy TestAgyGatewayEndToEnd
mindfs/server/internal/agent/proxy TestCodexProviderSwitchItemIDsLive
mindfs/server/app TestSessionLinkWorkerCLI
mindfs/server/app TestSessionLinkRegisteredSenderCLI
mindfs/server/internal/api/usecase TestSessionNameRunnerRealAgent
mindfs/server/internal/api TestTaskCodexRouterProviderSmoke
mindfs/server/internal/kanban TestProjectRegisteredWorktree

# web 目录
npm test -- --maxWorkers=1 --minWorkers=1  # exit 1
 ↓ tests/e2e-message-behavior.test.mjs (1 test | 1 skipped)
 ↓ tests/e2e-pending-indicators.test.mjs (2 tests | 2 skipped)
 ↓ tests/e2e-pending-signal.test.mjs (1 test | 1 skipped)
 ✓ tests/css-entry-hub.test.mjs (4 tests) 177ms
 ↓ tests/e2e-stream-ownership.test.mjs (1 test | 1 skipped)
web/tests/session-virtualization.tsx: 513
 ↓ tests/multi-node-root-routing.test.mjs (1 test | 1 skipped)
 ✓ tests/task-icons-inventory.test.mjs (1 test) 6ms
 FAIL  tests/reviewer-architecture-rules.test.mjs > all frontend source files stay under 500 lines
AssertionError: frontend hard-line violations:
web/tests/session-virtualization.tsx: 513
 FAIL  tests/session-bottom-bar.test.mjs > 等待、流式和回复完成之间切换，每轮只有一组复制和 Fork
Error: Test timed out in 5000ms.
 Test Files  2 failed | 411 passed | 5 skipped (418)
      Tests  2 failed | 1661 passed | 6 skipped (1669)

./node_modules/.bin/vitest run tests/session-bottom-bar.test.mjs tests/reviewer-architecture-rules.test.mjs --maxWorkers=1 --minWorkers=1  # exit 1
 ✓ tests/session-bottom-bar.test.mjs (13 tests) 1743ms
web/tests/session-virtualization.tsx: 513
 Test Files  1 failed | 1 passed (2)
      Tests  1 failed | 15 passed (16)

python3 tests/scroll-gesture-browser.py  # exit 0
python3 tests/reading-browser.py  # exit 0
./node_modules/.bin/tsc --noEmit -p tsconfig.json  # exit 0

# 仓库根目录
go run ./scripts/check-upstream  # exit 0
· baseline = 9ab957221ee275820e7990017d9283f9fff16509（upstream/main）· 668 组

✓ 全部通过：5010 个 delta 文件被 668 组完整覆盖

GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build  # exit 0
✓ built in 50.05s
go run ./server/cmd/ui-manifest -dist web/dist -build-version "v0.5.7-6000-1162-gef8e854a" -min-server-build "v0.5.7-6000-1162-gef8e854a"
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1162-gef8e854a min_server=v0.5.7-6000-1162-gef8e854a
go build -ldflags "-X main.version=v0.5.7-6000-1162-gef8e854a -X mindfs/internal/deploy.Prefix=/mindfs" -o mindfs ./cli/cmd
go version -m ./mindfs
build	vcs.revision=ef8e854aafb205ce870eed5bb3f6cd1af8d6356f
build	vcs.modified=false
sha256sum mindfs web/dist/ui-manifest.json
290d64f869cf6c576734c16fa66a408f18e619df33585e87b73a7a25c9f3b04a  mindfs
4975ef6f26284bbb4b4bec7332214a6a10d75c8b064bc66b4313e9f60228c566  web/dist/ui-manifest.json
```

初版 Web 全量 1662 项通过、6 项跳过，仅文件行数门禁失败。最终版额外出现会话底栏 5000 ms 超时，原设置定向复跑通过，保留全量失败。文件行数在两轮全量和复跑均失败。git show 5899d931:web/tests/session-virtualization.tsx | wc -l 为 499，e57604af 为 513，基线与候选 blob 同为 a1d5a2921996abd850d1b59dec44e4b293d05bb1。需要将该夹具拆分到每文件不超过 500 行后重跑门禁。本轮依范围只修复迁移，未修改前端或规则。

### 后续主干增量和恢复点

末次核对 main 为 dbfa69c99cd4ae227737504bc7687a88aa322a23，tree 1751ad71cca52b25a9f65322e15ccfb557ceb3cd。新增 1a63b81f 空白会话入口与胶囊样式、dbfa69c9 标题展示，10 个路径、243 行新增、35 行删除。server 未变，超行文件仍为 513 行。以下增量未纳入候选。

```text
git diff --name-status e57604af dbfa69c9
M	docs/upstream-customizations.yaml
M	web/src/components/action/ComposerTopChips.tsx
M	web/src/components/app/SessionMainContent.tsx
M	web/src/components/session/SessionHeaderMenu.tsx
M	web/src/components/session/SessionViewerHeader.tsx
M	web/src/i18n/locales/en-US-sessions.ts
M	web/src/i18n/locales/zh-CN-sessions.ts
A	web/tests/empty-chat-browser.py
A	web/tests/fixtures/empty-chat.tsx
M	web/tests/session-maintenance.test.mjs
```

主根曾出现并发 Web 修改，末查干净。候选受测前后原登记树均干净。用户服务状态 active，PID 21732。仅运行 bash scripts/deploy-all.sh --list-targets，输出 pc-wsl hasee-wsl fn pc hasee home。未写 main、推送、安装、分发、重启或访问生产库。报告提交后保留在 task-317-f26b9ff9，请按上述固定提交复核。尚需 Web 门禁通过、正式独立复核和发布前实时对账。现场卡片读取另待实际生效后验证。

## 主干 Web 门禁修复与复测

本轮使用系统提供的目录 `.worktree/task-317-f26b9ff9` 和分支 `task-317-f26b9ff9`。旧报告 `171b938ecdb37c5e2301c784961ef71ffd9e9476` 的父提交为原受测版本 `ef8e854aafb205ce870eed5bb3f6cd1af8d6356f`。开工 HEAD `0ca2d57a5156f66b0289662972c0d87b352a0388` 保留该报告为父提交，两者 tree 都为 `04bd18a2ba9c6c257c5f38fa36a739c26cbfa23f`。在原分支正常合入开工时的 main `dbfa69c99cd4ae227737504bc7687a88aa322a23`，tree `1751ad71cca52b25a9f65322e15ccfb557ceb3cd`，形成双亲提交 `a318d09a0e5e3a43ea417725c6bb0f822be19c4e`。另一目录 `.worktree/task-317` 仍在 `0ca2d57a`，未改动该目录或路由登记。当前候选及报告以本段提交号为准。

实际受测、构建版本是 `bd07584799c6b30a0d47c449ba623886be7c48a4`，tree `86ecac750d3d8352097bd3a83b2be4bb7488ded0`。随后 `538b2aad70ae7314d570d1f8ee0336875ec97acc`，tree `f9b022e70b32de0b29fdecfead277794edfc1f87`，只删去定制清单锚点在分隔冒号后的一个空格。终版清单检查和补充定向复跑在 `538b2aad` 完成。以下是 `git diff --name-status dbfa69c9 538b2aad` 的完整路径：

```text
A docs/analysis/owner-evidence-317-release.md
A docs/analysis/project-router-owner-evidence-verification-tests.txt
A docs/analysis/project-router-owner-evidence-verification.md
M docs/upstream-customizations.yaml
M server/app/project_owner_evidence_test.go
M server/internal/kanban/project_native.go
M server/internal/kanban/project_native_test.go
M web/tests/selection-containment.test.mjs
A web/tests/session-scroll-intent-checks.ts
M web/tests/session-virtualization.tsx
```

原受测 `ef8e854a` 和 `538b2aad` 的 server、go.mod、go.sum 完全一致，server tree `42cf0bcdbd9ea98891d31f61e8c0921af5f34833`。本轮未改迁移实现，之前四阶段旧版 → 新版 → 旧版 → 新版的触发器计数 1/0/1/0、停止与回执保留、未重复派发仍对应相同服务端代码和 Go 依赖。候选 web tree `37623072005b2305625c117c2d3f8a990b3077bb`。与当前 main 相比，`web/src`、`scripts`、`Makefile`、Go 模块文件和 Web 包及锁文件逐路径相同。构建使用本机工具链与同一隔离树的 Web 依赖；嵌入构建版本与 UI manifest 指向实际受测提交。

main 中的浏览器夹具仍为 513 行，复现同一硬门禁。将独立 `runScrollIntentChecks` 移到相邻 helper 后，入口 478 行，helper 37 行，保留 `window.runScrollIntentChecks` 与原滚轮、触摸、追加和到底恢复断言。另按 `dbfa69c9` 已实现的标题全文浮层更新选区契约，验证 `userSelect: "text"` 并继续拒绝 `userSelect: "none"`。两处均为测试改动。

```text
# web 目录，固定 bd075847
npm test -- --maxWorkers=1 --minWorkers=1  # exit 0
 ✓ tests/session-bottom-bar.test.mjs (13 tests) 2000ms
 ✓ tests/selection-containment.test.mjs (10 tests) 10ms
 ✓ tests/css-entry-hub.test.mjs (4 tests) 123ms
 ✓ tests/reviewer-architecture-rules.test.mjs (3 tests) 114ms
 Test Files  413 passed | 5 skipped (418)
      Tests  1663 passed | 6 skipped (1669)

# web 目录，538b2aad
./node_modules/.bin/vitest run tests/css-entry-hub.test.mjs tests/session-bottom-bar.test.mjs tests/selection-containment.test.mjs tests/reviewer-architecture-rules.test.mjs --maxWorkers=1 --minWorkers=1  # exit 0
 Test Files  4 passed (4)
      Tests  30 passed (30)
./node_modules/.bin/tsc --noEmit -p tsconfig.json  # exit 0，无输出
python3 tests/reading-browser.py && python3 tests/scroll-gesture-browser.py && python3 tests/empty-chat-browser.py  # exit 0
390 passed
1024 passed
320 passed
390 passed
1024 passed

# 仓库根目录，锚点修正前及修正后
go run ./scripts/check-upstream  # bd075847，exit 1
✗ check-upstream 未通过：1 处分组不自洽
go run ./scripts/check-upstream  # 538b2aad，exit 0
✓ 全部通过：5013 个 delta 文件被 669 组完整覆盖
```

已在 Chromium 调用拆出的 `window.runScrollIntentChecks()`，滚轮和触摸各 12 步及恢复断言通过。全量 Web 的跳过沿用原测试条件，详见 `/dev/shm/task317-web-final.log`。本轮未再出现底栏超时。

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build  # bd075847，exit 0
✓ built in 1m 11s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1170-gbd075847 min_server=v0.5.7-6000-1170-gbd075847
go version -m ./mindfs
build vcs.revision=bd07584799c6b30a0d47c449ba623886be7c48a4
build vcs.modified=false
sha256sum ./mindfs web/dist/ui-manifest.json
0c3cd9e92d905571a0d61f026d982a71ea65315a98474266c9c5af4eb880915f  ./mindfs
01f413de583a9d61a3e6cdb90966508ed642c092f143be777cad708fb7691c9f  web/dist/ui-manifest.json
```

构建保留原 Vite 大 chunk 警告。本轮构建回执位于 `/dev/shm/task317-build-final.log`。清单锚点和本报告的提交不生成新运行版本。

## Go 全量门禁结论与阻塞

唯一全量 Go 命令为 `GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./...`，启动时固定在 `bd07584799c6b30a0d47c449ba623886be7c48a4`；该提交到终版 `538b2aad` 只有定制 YAML 锚点中冒号后一个空格变化，Go 源码、模块依赖和 server tree 完全一致。命令退出 1，不得记作通过。

原始结果：

```text
--- FAIL: TestProjectDialogDispatch (0.52s)
testing.go:1464: TempDir RemoveAll cleanup: unlinkat /dev/shm/TestProjectDialogDispatch3610407821/001/mindfs: directory not empty
FAIL mindfs/server/app 45.845s
panic: test timed out after 25m0s
TestInterruptBackgroundTurnDoesNotArmTurnInterrupted (24m59s)
FAIL mindfs/server/internal/agent/claude 1500.009s
```

Claude goroutine 栈停在 fake transport 的 `Connect` 等待。精确命令 `GOMAXPROCS=2 go test -p=1 ./server/internal/agent/claude -run '^TestInterruptBackgroundTurnDoesNotArmTurnInterrupted$' -count=1 -timeout=25s` 单独退出 0，`ok mindfs/server/internal/agent/claude 0.060s`。`GOMAXPROCS=2 go test -p=1 ./server/app -run '^TestProjectDialogDispatch$' -count=3 -timeout=45s` 退出 0，`ok mindfs/server/app 2.412s`。这些重现结果不能覆盖 Go 全量失败。server 测试文件与 main 具有相同 blob，所以失败未由本候选改动引入的证据较强，具体并行全量挂起原因仍未定位。

全量门禁在到达上述硬超时前处理了相关 owner-evidence 包。JSON 回执含 `TestProjectOwnerEvidenceWorkspace`、`TestProjectOwnerEvidenceMigrated`、`TestProjectOwnerEvidenceReadBinding` 和 `TestNativeMigrationPreservesStopsAndReceipts` 通过记录；读取正反例、页间账户/负责人/解绑、项目/根变化、分页及快照覆盖沿用上述隔离测试记录。四阶段升级、旧版回读、再次升级的合成库结果仍是 1/0/1/0。仍缺真实 owner_evidence 当前资格在旧版迁移和回退后的完整现场复验。#313/#315 发布前独立复核尚无通过回执。

`538b2aad` 上重新执行 `go run ./scripts/check-upstream` 通过，覆盖 5013 个 delta 文件、669 组；CSS 4 项、会话底栏 13 项、选区 10 项和架构结构 3 项的集中复跑合计 30 项通过。隔离候选未触碰主根、main、远端、部署或服务状态。

本轮运行前观察到 `systemctl --user show mindfs` 为 active，MainPID 21732，enabled；系统单元 inactive、MainPID 0、disabled。脚本语法检查通过，`bash scripts/deploy-all.sh --list-targets` 原行输出 `pc-wsl hasee-wsl fn pc hasee home`。这是目标枚举，不表示已选定发布清单。Router 本轮范围要求停留在隔离验证和负责人独立复核前；全量 Go 失败也未达到门禁。当前没有 main 合入、push、安装、分发、停服或重启。

当前候选 `538b2aad70ae7314d570d1f8ee0336875ec97acc`。报告第一受控提交会作为该候选的直接子提交。其后的 clean build 与报告收尾提交号在下一节补入，运行对象与受测候选 SHA 分开记录。

## 构建回执与终版提交关系

在第一份阻塞报告提交 `6c402e891a10bea433c73dadf6b2fbc2461132f3` 上重新执行干净构建：

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build  # exit 0
✓ built in 44.83s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1172-g6c402e89 min_server=v0.5.7-6000-1172-g6c402e89
go version -m ./mindfs
build vcs.revision=6c402e891a10bea433c73dadf6b2fbc2461132f3
build vcs.modified=false
sha256sum ./mindfs web/dist/ui-manifest.json
dfd37fc2ca07e74d698abde2717a2608836741ef97928db95c4b8c41974d2ad5  ./mindfs
a062cc887fd68451d9e08315ec73b47dc4154716917b8b4f14ef28f20aca4d47  web/dist/ui-manifest.json
```

该构建提交 `6c402e89` 的父提交是完整受测代码候选 `538b2aad70ae7314d570d1f8ee0336875ec97acc`，tree `f9b022e70b32de0b29fdecfead277794edfc1f87`。构建只把报告纳入 Go 版本元数据，没有代码输入变化。终版报告提交的父提交固定为 `6c402e89`，运行候选 SHA、构建 SHA 与报告 SHA 分开追踪。最终报告增补不触发重新构建或部署。最终工作树检查、报告 SHA、tree 和 main 漂移回执在最终报告提交后核对。

## 最终对账时主干增量

最终对账时本地 main 已从测试基线 `dbfa69c99cd4ae227737504bc7687a88aa322a23` 前移到 `44554adaf0c73d49cde60d82a545ec8ec7c60dc6`，tree `c8c21cc567d05f251f21bd3c03f8df62565ed40f`。新增提交 `44554ada` 的父提交为 `dbfa69c9`，仅添加 `server/internal/kanban/project_intake_split_recovery_test.go`（55 行）和在 `docs/upstream-customizations.yaml` 登记两行；总差异 2 路径、57 行新增。候选 `538b2aad` 没有这个测试，不能声称覆盖该主干增量。远端 main 在最终对账时仍为 `7f21022878d49f18aa4d9d3b97d676a9ddf6cc36`，是本地 main 祖先。按本轮“记录增量、不循环追赶”的范围，未将 `44554ada` 混入候选；它是独立复核与后续重集成需要明确纳入的增量。

最终复核中的分支仍为 `task-317-f26b9ff9`。最终报告 HEAD 以包含本节的独立文档提交为准，直接父提交是报告收尾提交 `88e5141e824a2a3d6c3de5a82e104d5240682d15`；build commit 是 `6c402e891a10bea433c73dadf6b2fbc2461132f3`，受测代码候选是 `538b2aad70ae7314d570d1f8ee0336875ec97acc`。报告和受测代码相对该候选的变化只在报告文件。最终隔离工作树无未提交源码变更。最终 `check-upstream` 退出 0，覆盖 5013 个 delta 文件、669 组。

## 2026-12-29 Go 全量失败修复

修复提交 0ecb3c929e1875315490a97da1ee28b8c0c0e84b，tree a1feaea262f7404126cb0e99e6ad7692abf99816，父提交 be6a5cd0ac381bbecc5e6bdae8b535caee6e58b8。只改三个 Go 测试文件：

```text
M server/app/project_dialog_dispatch_test.go
M server/internal/agent/claude/session_cancel_stalled_test.go
M server/internal/agent/claude/session_interrupt_background_test.go
```

两个 Claude 用例共用的 fake transport 原先在 Write(initialize) 内同步投递响应。SDK 在 Write 返回后才登记 initialize 响应 waiter，message pump 有机会先消费响应并报为未识别请求，导致初始化永久等待。两个用例现在用 Go testing/synctest 固定 fake 的交互时序，等 SDK 已阻塞在注册后的 waiter 才投递响应，并用带超时的测试 context 限制失控等待。原 25 分钟全量失败栈显示测试停在 SDK waitForSDKResponse，fake reader 等待 transport 输入；同步响应已由提交前验证，且已观察到有界测试中的预期 context deadline exceeded 红例。服务端生产代码未改。

TestProjectDialogDispatch 结束前未等异步项目对话 supervisor 和 workflow 退出，临时目录可能在工作仍进行时被移除。测试清理现在先停止 supervisor，再等待任务 workflow idle，之后测试 context 才取消、临时目录才清理。未修改生产派发行为。

修复后定向重复结果：

```text
GOMAXPROCS=3 go test ./server/internal/agent/claude -run '^(TestInterruptBackgroundTurnDoesNotArmTurnInterrupted|TestCancelStalledTurnConvergesWithoutResult)$' -count=200 -timeout=20s
ok  mindfs/server/internal/agent/claude  0.096s

GOMAXPROCS=3 go test -race ./server/internal/agent/claude -run '^(TestInterruptBackgroundTurnDoesNotArmTurnInterrupted|TestCancelStalledTurnConvergesWithoutResult)$' -count=30 -timeout=30s
ok  mindfs/server/internal/agent/claude  1.131s

TMPDIR=/dev/shm GOMAXPROCS=3 go test -p=2 ./server/app -run '^TestProjectDialogDispatch$' -count=60 -timeout=90s
ok  mindfs/server/app  21.966s
```

app 压力复跑沿用 tmpfs 作为快速重复诊断；最终完整门禁使用正常 TMPDIR，没有 tmpfs 覆盖。

固定提交 0ecb3c929e1875315490a97da1ee28b8c0c0e84b 上的完整 Go 门禁退出 0：

```text
GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./...  # exit 0
server/app: pass, 49.323s
server/internal/agent/claude: pass, 2.949s
server/internal/kanban: pass, 318.785s
JSON package events: 56 pass, 11 no-test-files
JSON test events: 8612 pass, 18 skip, 0 fail
```

完整原始回执留在 /dev/shm/task317-go-fixed.log。本轮 go run ./scripts/check-upstream 仍 exit 0，覆盖 5013 个 delta 文件、669 组。此前通过的 Web 全量和浏览器证据适用于本次三项改动之外的同一 Web tree；修复提交只修改上述 Go 测试文件。

0ecb3c92 仍基于 dbfa69c9。main 的 44554ada 新增 split-intake recovery 测试依旧未集成、未纳入本轮门禁。Go 全量修复已完成，但发布阶段仍须先完成独立复核并重新纳入主干增量。本次没有 main 写入、推送或部署。

本轮在干净树 f945a4e650f974651677a0b111cf64312142c328 构建，该提交相对受测 0ecb3c92 仅增补本报告。构建退出 0，Vite 保留大 chunk 警告。

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build
✓ built in 45.05s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1176-gf945a4e6 min_server=v0.5.7-6000-1176-gf945a4e6
vcs.revision=f945a4e650f974651677a0b111cf64312142c328
vcs.modified=false
1a5c96a78857175b9c94ebd53b6e968279db35973b8ec4eb64c6325196569f7e  ./mindfs
cbe68525e1cc763882915caf71d82852c9de99dc4bdc30dfa55f7dfbaa604038  web/dist/ui-manifest.json
```

## 2026-12-29 复测主干最新增量

按最新已提交 main `b8f2fc9fe63fdf48817cc454c36bffbae67ec36f`（tree `39cfb455cd6cab8932a4ce45c2a0096fbaec4030`）把新增两个测试对象及清单登记合入候选。合并候选 `c1fa7c043a2e9aece0d0bb30f860128d439f16b0` 的 tree 为 `2673c6fe64caae74c98d6a72cce46691cc872d4b`，父提交为修复候选 `6daf9181ff5cd78e61a13e698cbddbaf278eb21b` 和 main `b8f2fc9fe63fdf48817cc454c36bffbae67ec36f`。

相对最新 main 的差异包含已登记的 owner-evidence 测试、项目修复和 Web 滚动测试；main 本轮新增的 `server/internal/kanban/project_attachment_test.go` 与 `server/internal/kanban/project_intake_split_recovery_test.go` 均保留。相对修复候选新增路径仅为 main 带来的上述 split recovery 测试、附件测试和清单两行。`web` tree 与上一轮全量 Web 通过的对象完全一致。

固定 c1fa7c04 的 Go 全量在不覆盖系统 TMPDIR 的配置下通过：

```text
GOMAXPROCS=3 go test -count=1 -p=2 -json -timeout=25m ./...  # exit 0
server/app: pass, 38.717s
server/internal/agent/claude: pass, 2.853s
server/internal/kanban: pass, 334.681s
JSON package events: 56 pass, 11 no-test-files
JSON test events: 8610 pass, 18 skip, 0 fail
```

在 c1fa7c04 上的 clean build 也通过：

```text
GIT_DIR="$(git rev-parse --absolute-git-dir)" GIT_WORK_TREE="$PWD" GOMAXPROCS=2 make build
✓ built in 57.16s
ui-manifest: web/dist/ui-manifest.json files=289 build=v0.5.7-6000-1180-gc1fa7c04 min_server=v0.5.7-6000-1180-gc1fa7c04
vcs.revision=c1fa7c043a2e9aece0d0bb30f860128d439f16b0
vcs.modified=false
6aac2eb8f50b817343ab6801148bc237a85209815439bc21e29b76274f1d3dc3  ./mindfs
5c67d4940d5ed159167cb1332f348b7d247604853c03f306e0e1b6e3e5ffc2b5  web/dist/ui-manifest.json
```

在 c1fa7c04 上 `go run ./scripts/check-upstream` exit 0，覆盖 5014 个 delta 文件、669 组。修复后 Web 的 1663 pass / 6 skip、类型和三项浏览器脚本结果来自相同 Web tree。平台环境重启前复查仍为用户单元 active、MainPID 21732、enabled，系统单元 inactive、MainPID 0、disabled。

本次直接查询 task 的复核决议被 MindFS CLI 以 exit 13 拒绝，原行 `denied: actor must be resolved by the server from a managed identity` 和 `code=actor_unresolved`。本报告未收到独立复核通过回执。部署脚本默认枚举 pc-wsl、hasee-wsl、fn、pc、hasee、home；hasee-wsl 在 node-roles.md 中标为待登记并标注重启需授权，部署记录中没有本任务已批准的精确节点表。当前用户消息要求合并并准备部署，未明确触发正式分发。此节验证了主干基线和候选；复核通道及本次精确部署节点仍是正式分发前缺项。

c1fa7c04 为本轮唯一受测代码候选。其后报告单独提交，并在 main 合并前核对主干、树与差异。

## 2026-12-29 正式分发前回执

用户明确选择部署脚本完整缺省目标集 pc-wsl、hasee-wsl、fn、pc、hasee、home，并直接要求忽略独立复核继续执行。该决定仅作为本次用户决策记录，不表述为独立复核已通过。#315 保持只读；未调用其任务重试、派发或恢复命令。此处的 hasee-wsl 是当前 main 节点表中的已登记 worker。

分发前 main 为本地 merge commit 8b87a80864a40b7322fb4112636425bd4aff9331，tree 09f0777fb0f0eee1b475ca3f6791259146927be1，工作树干净；origin/main 为 7f21022878d49f18aa4d9d3b97d676a9ddf6cc36，是本地 main 祖先。本地 main 前进采用普通合并，没有改写历史。修复及最新主干完整 Go 门禁候选 c1fa7c043a2e9aece0d0bb30f860128d439f16b0，tree 2673c6fe64caae74c98d6a72cce46691cc872d4b。main 合并对象与 c1fa 的服务端、Web、CLI 构建输入相同；多出的变更为报告文档。

分发前运行状态和可重启服务归属如下。所有 Linux 目标都为 user unit active/enabled，系统级 mindfs 单元 MainPID=0/inactive；Windows 目标使用已运行的 mindfs 用户计划任务。Linux 暂存目录均不存在，Windows 用户目录也未见 deploy 脚本传输暂存文件。

| 目标 | 服务 PID / 监听 | 运行版本 | 安装二进制 SHA-256 | 活跃信号 |
|---|---|---|---|---|
| home | 21732，127.0.0.1:7331 | v0.5.7-6000-1099-g7f210228 | 由进程 /proc/21732/exe 对账，部署前保留 CLI 状态 | mindfs status busy=true |
| pc-wsl | 3124483，127.0.0.1:7331 | v0.5.7-6000-1099-g7f210228 | 6c51d8ab33eff0b62ad2fce827a24bddef446e798161c37ca7a2b62ff55832a9 | busy=false |
| hasee-wsl | 1124583，127.0.0.1:7341 | v0.5.7-6000-1099-g7f210228 | 6c51d8ab33eff0b62ad2fce827a24bddef446e798161c37ca7a2b62ff55832a9 | busy=true |
| fn | 2372308，*:7331 | v0.5.7-6000-1099-g7f210228 | 6c51d8ab33eff0b62ad2fce827a24bddef446e798161c37ca7a2b62ff55832a9 | busy=false |
| pc | 53460，Windows Session 0，7332 | v0.5.7-6000-1099-g7f210228 | DB91E3BCA7B109AE0D27470AE9E930E19FD05F9AE243F23A207E041E7AD9D4C9 | busy=false |
| hasee | 30892，Windows Session 0，7331 | v0.5.7-6000-1099-g7f210228 | DB91E3BCA7B109AE0D27470AE9E930E19FD05F9AE243F23A207E041E7AD9D4C9 | busy=false |

节点 CLI 对五个远程节点的 online 查询均返回 online。home 不是 relay 节点，node online 返回 offline；其本机 user service active，MainPID 21732 正监听 7331，mindfs status 返回 controller。PC 及 hasee 各有一个 Session 0 服务进程和一个登录会话进程，计划任务 mindfs 为 Running；PID 已区分，旧二进制哈希相同。Linux status 保存的 last_error 是历史状态文字，当前 user unit active、CLI 仍响应、端口由对应 PID 监听。分发时以重启后的独立 PID、CLI 版本和脚本对账结果判定生效。

mindfs session list 返回 63 个受管会话，home 与 hasee-wsl 的 CLI busy 信号为 true，包含本卡当前会话。重启会中断活跃托管会话。恢复位置为本报告和 main pre-deploy receipt commit；恢复时先用 mindfs status/session list 与服务 journal 对账各目标现状，再只补尚未完成的单目标核验，禁止重跑整次 deploy-all。

脚本副作用已核对：仅走 bash scripts/deploy-all.sh；其提交推送后运行 Go/Web 门禁、make build/install，部署 Linux 用户单元并重启 Windows mindfs 计划任务，最后读取版本、进程与静态资源摘要。WSL/FN 只删除本次使用的 ~/.mindfs-deploy 暂存目录，预检时均不存在。Windows 更新器先保留旧包并做哈希/健康验证，失败按 updater 日志回滚；服务端静态目录由新包替换。主控当前为 user service，因此 controller-service.sh 走 systemd-run --user 重启路径，不操作 system unit。发布版本记录由脚本在 /tmp 生成。

此节 commit 是重启前持久 receipt。它记录脚本唯一入口、六个授权目标、运行前 PID/version/hash、活跃会话影响和会话恢复检查点。正式执行前最后核对 branch=main、receipt commit 与 worktree clean。部署进程一旦中断，先读取日志及全部目标现状，不能重试已完成步骤。

## 2026-12-29 部署后对账与会话恢复

正式合并 commit 为 47e4d841ed410272e8d21314d5c3f97189f5cda2，tree 4ae0f78b4a844894e93e2cdbb3d9249f0d75e43e；其父提交为 8b87a808 和分发前 receipt commit 28249a18。origin/main 现在与本地 main 同为 47e4d841，正常快进推送完成。当前 main 工作树 clean。

唯一入口 bash scripts/deploy-all.sh 在正确 main 工作树完成门禁、push、build/install 和六个目标的更新过程：

```text
Go 全量 通过
tsc 通过
web 测试通过，Vitest 1663 项通过
check-upstream 通过
To github.com:ChanceAroundYou/mindfs.git
   7f210228..47e4d841  main -> main
本机已安装 v0.5.7-6000-1185-g47e4d841
```

构建对象来自 main commit 47e4d841，构建版本 v0.5.7-6000-1185-g47e4d841，ui-manifest 289 files。主控二进制及三个 Linux worker 安装文件的 SHA-256 均为 34d39ff04d05f91ffac6d5a91a695463d1b7670b44e557a8dcc85cb727f372d5；Windows PC 与 hasee 运行二进制的 SHA-256 均为 cf414c31feb8a8b40b886410cdfc77cef154f418693b67152e925ac8bbc02fed。

部署后各目标的独立状态：

| 目标 | 重启后 PID / 可执行文件 | CLI 实际版本 | 状态与静态资源证据 |
|---|---|---|---|
| home | PID 2748397；/home/xiaokubao/.local/bin/mindfs | v0.5.7-6000-1185-g47e4d841 | user unit active/enabled；system unit inactive/disabled/MainPID 0；127.0.0.1:7331 由 PID 2748397 监听；running exe SHA 与构建一致；UI index、JS、CSS 与 build/dist 各自逐字节 SHA 相同；status role=controller |
| pc-wsl | PID 3152466；/home/nnb/.local/bin/mindfs | v0.5.7-6000-1185-g47e4d841 | user unit active/enabled；system mindfs unit inactive/MainPID 0；7331 监听；CLI status 响应；node online |
| hasee-wsl | PID 2667357；/home/niannianbao/.local/bin/mindfs | v0.5.7-6000-1185-g47e4d841 | user unit active/enabled；system mindfs unit inactive/MainPID 0；7341 监听；CLI status 响应；node online；busy=true |
| fn | PID 3463594；/vol1/1000/.local/bin/mindfs | v0.5.7-6000-1185-g47e4d841 | user unit active/enabled；system mindfs unit inactive/MainPID 0；7331 监听；CLI status 响应；node online |
| pc | PID 55340，Session 0，用户安装目录内 mindfs.exe | v0.5.7-6000-1185-g47e4d841 | mindfs 计划任务 Running；7332 监听；updater 哈希验证通过；health 200，/mindfs/ 200，桌面壳/WebView2 存在 |
| hasee | PID 32492，Session 0，用户安装目录内 mindfs.exe | v0.5.7-6000-1185-g47e4d841 | mindfs 计划任务 Running；7331 监听；updater 哈希验证通过；health 200，/mindfs/ 200，桌面壳/WebView2 存在 |

PC 与 hasee 安装后的 web index SHA-256 均为 7bfe3c3ed5d14240b1664fdeb216b4bee725c9676cdd942a3dd4f18525480b3e，JS assets/index-Dm8JHy6B.js 均为 ae16abe577d1861117e81ef9c77c87467fdea70b221051a29f86fa82ddb22c2b，CSS assets/index-DBYWdht3.css 均为 4f0e4de8c7c9293c6fc5b251657cf309e83ea6fd97f82a608eda56b5af361bfd。它们分别与 web/dist 对应文件的 SHA-256 完全一致。Windows 更新器回执另分别记录 pc web tar sha 145f581f5732d12076a86d60b0503921361aae913e877120e2211c5aea502a43、hasee web tar sha a131fe22ded70fe5af084c1b1c8e1c29b430f1dd9a367990bd36b76d75563fc9。

home user service 的独立重启 journal 显示 01:23:22 启动、01:23:39 服务接管 7331，PID 2748397，运行文件与安装文件一致。systemd-run transient unit Result=success、ExecMainStatus=0。重启后 mindfs status 返回 v0.5.7-6000-1185-g47e4d841、role=controller；session list 仍返回 63 项，当前会话 key 1798465433-ac96103d8806 可读取且仍处于活动 worktree。hasee-wsl status 仍报 busy=true，表示有活跃托管会话；按授权完成服务重启后，该节点仍 online 并以新版本响应。

外层 deploy-all 执行会话在 home service 重启时中断，日志缺少最终的总计成功行，未收到其 shell 最终退出码。中断后已检查无 deploy-all/deploy-wsl/deploy-win 进程；不重跑脚本。所有六个目标的当前版本、PID、可执行文件、监听/健康状态、Windows 静态 bundle 与主控静态 bundle 已独立核对，home transient restart journal 成功。首个错误路径 /dev/shm/task317-ship.log 是在隔离 worktree 上触发，脚本只因分支不是 main 退出，未执行任何部署操作；实际部署日志为 /dev/shm/task317-ship-main.log。没有 rollback 触发，Linux 备份留在各目标 .mindfs-backups 对应 20261229-0120xx 目录，Windows updater 备份留在 package backups 对应 20261229-012154 / 012241 目录。

用户明确要求忽略独立复核继续执行；这不构成独立复核通过回执。owner_unknown 通道仍不可用，因此没有向负责人发送其他卡验收消息。#300、#304、#313 现场 owner_evidence 独立复验仍留待负责人处理。本报告 post-deploy 更新只提交于本任务隔离分支，不会触发再次部署。
