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
