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
