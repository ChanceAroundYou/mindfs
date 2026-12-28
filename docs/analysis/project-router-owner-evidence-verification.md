# #313 项目主对话读取负责人证据

**本地结论**　基线把项目主对话标识和工作台账户标识当成同一种 ID，误拒了已核实的工作台负责人。两张合成卡均在首屏复现，修复后分别按顺序读完 3 页和 4 页，各自重读得到相同的 snapshot。结果供项目负责人独立复核。#300、#304 仅提供症状，实际委托、部署版本和拒绝位置仍未知。

## 范围和入口

在 `/home/xiaokubao/projects/mindfs/.worktree/task-313-6459102b` 核对独立 Git 目录和初始状态。以下为本卡原行。

```text
$ git rev-parse --show-toplevel --git-dir --git-common-dir HEAD
/home/xiaokubao/projects/mindfs/.worktree/task-313-6459102b
/home/xiaokubao/projects/mindfs/.git/worktrees/task-313-6459102b
/home/xiaokubao/projects/mindfs/.git
94ab4bc7fe88cae9b5e191b132f6e03bc3356e09
$ git status --porcelain=v1 --branch --untracked-files=all
## task-313-6459102b
```

应用测试使用隔离配置、合成账户和所有权索引、临时 SQLite 库及独立 Git 仓库。替身只负责模拟模型和适配器能力探测。应用按 `workspace_build.go` 装配动态来源，夹具在读回合前准备好两份持久负责人绑定，没有签发或延长只读委托。两卡均为项目方 active、代次 2，各自有当前 Run、独立 Git worktree 和仅本卡出现的 1,600 行标记。

| 完整 task | run_id | 仓库内路径 | 分支 |
|---|---|---|---|
| 项目根对照 | — | `.` | `main` |
| `task-amber` | `run-amber` | `.worktree/task-amber` | `task-amber` |
| `task-violet` | `run-violet` | `.worktree/task-violet` | `task-violet` |

1. `PostProjectDialogMessage` 触发主对话调度。测试在同一回合调用真实工具 Handler。主树省略选择器，任务树用 `task_id` 调 `router_git_inspect` 和 `router_read_file`，分别核实 HEAD、清洁状态与 `main.go` 内容。证据请求形如 `{"view":"owner_evidence","task":"task-amber","run_id":"run-amber","offset":0}`。
2. `server/internal/kanban/project_dialog_read.go` 的 `projectDialogToolSpecs` 绑定回合并动态核对项目、根路径、有效期和能力。`project_observation.go` 的 `projectInspect` 先检查回合读取目标、唯一任务和逐卡资格。`projectPreflight` 只展示状态。资格缺失会返回 `ErrProjectDialogActionNotPiloted`，错误 Run 在 `ownerEvidencePages.inspect` 返回 `ErrProjectCutoverTargetMismatch`。
3. `server/app/project_dialog_grant.go` 的 `resolveMandate` 核对索引、本地归属及决定版本。已核实的本地工作台负责人有既存的负责人读取路径，解析返回的 ActorID 为主对话 OwnerID，即 `project-main`。`server/internal/api/http_project_workspace.go` 和 `http_project_pilot_control.go` 调用 `BindProjectTask` 时使用 `ApprovalUser()`，持久登记的是工作台账户。应用层 `ProjectOwnerAccess` 能核实这两种身份的关系。非负责人缺少必要委托时，解析器直接拒绝。
4. `project_closeout_owner_evidence.go` 基线第 322 行在 `ownerReadBinding` 因 `pilot.ActorID != grant.ActorID` 返回 `ErrRouterReadUnauthorized`，早于选树、读取差异和分页。原 `project_closeout_owner_decision_test.go` 的 `ownerFixture` 把静态读取者设为 `ApprovalUser()`，因此原用例通过。新增主树对照仅切换为经核实的双身份模型也能复现。卡数、工作树位置和相同代次均非触发此错误的必要条件。

## 差异和拒绝边界

| 文件 | 变化 |
|---|---|
| `server/internal/kanban/project_closeout_owner_evidence.go` | 复用同一个实时来源核实身份，把已授权目标传给差异读取 |
| `server/app/project_owner_evidence_test.go` | 双卡真实入口、分页、重读、错卡、版本及工作树检查 |
| `server/internal/kanban/project_closeout_owner_binding_test.go` | 主树身份对照及回合内失效矩阵 |
| `docs/analysis/project-router-owner-evidence-verification.md` | 本报告 |

两个 ID 不同时，须同时满足动态来源确认 WorkspaceOwner、主对话负责人和读取者均为 project-main、根与版本匹配、无期限的持久负责人登记、登记账户等于当前工作台账户，以及同一来源再次通过 `ProjectOwnerAccess`。新路径将账户和 ownerRevision 纳入摘要。同 ID 的原有绑定摘要保持不变。限时委托仍要求身份一致。读边界继续验证能力和期限，任务树复用 `project_read_scope.go` 的 `projectWorktreeTarget` 检查根内路径、符号链接、Git 登记和分支。差异读取直接使用该目标。声明独立树但缺树或错绑时拒绝。

- 两卡按返回的 `next_offset` 逐页请求，校验字节连续、task、Run、revision、commit、完整标记行数和无他卡标记。中途无 snapshot，末页无下一游标，重读逐卡一致。不同夹具的临时路径和提交会变，摘要只在同一夹具内比较。
- 跨卡续页、跳一字节、首屏后修改 Run 版本均返回 `ErrProjectActionSubmitConflict`。任务登记撤销、错 Run、登记分支与 Git 不符分别命中未试点、目标不符、`WORKTREE_NOT_BOUND`。拒绝均检查返回内容为空。
- 主树矩阵覆盖 2 个成功对照及 13 个拒绝场景，含账户错配、错误主身份、缺负责人证明、静态声明、临时登记、限时委托错配、过期、撤销、动态来源消失、重签、委托决定版本变化、根实例变化、能力失效。矩阵使用合成动态来源。另跑应用层缺委托用例核对实际解析路径。

## 复现和复测

Go 1.26.5，仓库根目录，用户数据盘上建立隔离夹具目录。以下命令以本卡提交的测试为准。摘录保留测试输出原行，省略夹具初始化日志。所有测试均禁用 Go 测试结果缓存。

```bash
d=$(mktemp -d "$HOME/.cache/mindfs-313.XXXXXXXX")
isolated_go() {
  env -i PATH="$PATH" HOME="$d" TMPDIR="$d" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPROXY=off GIT_CONFIG_NOSYSTEM=1 go "$@"
}
isolated_go test -count=1 ./server/app ./server/internal/kanban -run '^(TestLCProjectPilotRootRegistration|TestProjectOwnerDecisionReproduction)$' -v
```

基线既有对照通过，2 个顶层测试，另有 3 个子测试。

```text
--- PASS: TestLCProjectPilotRootRegistration (0.27s)
ok  	mindfs/server/app	0.624s
--- PASS: TestProjectOwnerDecisionReproduction (0.98s)
ok  	mindfs/server/internal/kanban	1.304s
```

先仅新增测试，运行下列命令。基线退出 1，两个顶层测试失败，15 个子测试中 14 通过，1 失败。

```bash
isolated_go test -count=1 -v ./server/app ./server/internal/kanban -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
```

```text
    project_owner_evidence_test.go:156: read actor=project-main, pilot actor=workspace account, distinct=true, owner verified=true
    project_owner_evidence_test.go:210: router_git_inspect branch=main clean=true head_matches=true
    project_owner_evidence_test.go:210: router_git_inspect branch=task-amber clean=true head_matches=true
    project_owner_evidence_test.go:235: task-amber active eligible explicit_pilot generation=2
    project_owner_evidence_test.go:210: router_git_inspect branch=task-violet clean=true head_matches=true
    project_owner_evidence_test.go:235: task-violet active eligible explicit_pilot generation=2
    project_owner_evidence_test.go:243: task-amber owner_evidence offset=0: router read boundary unauthorized
    project_owner_evidence_test.go:243: task-violet owner_evidence offset=0: router read boundary unauthorized
--- FAIL: TestProjectOwnerEvidenceWorkspace (1.60s)
FAIL	mindfs/server/app	1.961s
    project_closeout_owner_binding_test.go:86: verified owner: router read boundary unauthorized
--- FAIL: TestProjectOwnerEvidenceReadBinding (7.87s)
    --- FAIL: TestProjectOwnerEvidenceReadBinding/workspace (0.69s)
FAIL	mindfs/server/internal/kanban	8.311s
```

修复后用 overlay 仅替换回基线实现，保留测试与工作树不变。再次退出 1。

```bash
base=94ab4bc7fe88cae9b5e191b132f6e03bc3356e09
file=server/internal/kanban/project_closeout_owner_evidence.go
git show "$base:$file" > "$d/baseline.go"
printf '{"Replace":{"%s":"%s"}}\n' "$PWD/$file" "$d/baseline.go" > "$d/overlay.json"
isolated_go test -overlay="$d/overlay.json" -count=1 -v ./server/app ./server/internal/kanban -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
```

```text
    project_owner_evidence_test.go:243: task-amber owner_evidence offset=0: router read boundary unauthorized
    project_owner_evidence_test.go:243: task-violet owner_evidence offset=0: router read boundary unauthorized
FAIL	mindfs/server/app	0.951s
    project_closeout_owner_binding_test.go:86: verified owner: router read boundary unauthorized
FAIL	mindfs/server/internal/kanban	4.850s
```

移除命令行 overlay 后重跑，退出 0，两个顶层测试和 15 个子测试全部通过。

```bash
isolated_go test -count=1 -v ./server/app ./server/internal/kanban -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
```

```text
    project_owner_evidence_test.go:243: task-amber pages=3 bytes=35590 snapshot=95654379b99671709aaa6590c92e9e1341448cb28249556e1d46abe0cd44d561
    project_owner_evidence_test.go:243: task-violet pages=4 bytes=37190 snapshot=c7ae0cce5fa726e6f4edc525baee44ed0e38f75ced9480672ed044f34786dc3a
    project_owner_evidence_test.go:247: task-amber pages=3 bytes=35590 snapshot=95654379b99671709aaa6590c92e9e1341448cb28249556e1d46abe0cd44d561
    project_owner_evidence_test.go:247: task-violet pages=4 bytes=37190 snapshot=c7ae0cce5fa726e6f4edc525baee44ed0e38f75ced9480672ed044f34786dc3a
--- PASS: TestProjectOwnerEvidenceWorkspace (2.05s)
ok  	mindfs/server/app	2.369s
--- PASS: TestProjectOwnerEvidenceReadBinding (3.56s)
ok  	mindfs/server/internal/kanban	3.879s
```

定向回归包含原有负责人决策、分页、复核、读取回合和缺委托测试。`all_pass` 包含顶层和子测试。与修复后双包命令按名称去重共 **19 个顶层测试、110 条 PASS 测试记录**，无失败或跳过。

```bash
set -o pipefail
isolated_go test -count=1 -v ./server/app -run '^TestLCProjectDialogGrantLifecycle$/^未授权不触发$' | awk '/^--- PASS:/ {top++} /--- PASS:/ {all++} /--- (FAIL|SKIP):/ {bad++; print} /^(ok[[:space:]]|FAIL|PASS$)/ {print} END {printf "top_pass=%d all_pass=%d fail_or_skip=%d\n",top,all,bad}'
isolated_go test -count=1 -v ./server/internal/kanban -run '^Test(ProjectOwner(Decision.*|EffectiveAccess|EvidenceReadBinding)|Audit(Unknown.*|MergedToolFailureOwnerDecision)|LCDialogReadTurn|ProjectCapabilitiesMixedOwnerAndDelegation)$' | awk '/^--- PASS:/ {top++} /--- PASS:/ {all++} /--- (FAIL|SKIP):/ {bad++; print} /^(ok[[:space:]]|FAIL|PASS$)/ {print} END {printf "top_pass=%d all_pass=%d fail_or_skip=%d\n",top,all,bad}'
```

```text
PASS
ok  	mindfs/server/app	0.560s
top_pass=1 all_pass=2 fail_or_skip=0
PASS
ok  	mindfs/server/internal/kanban	60.985s
top_pass=17 all_pass=107 fail_or_skip=0
```

## 风险与上线前待核

- 本次验证限于隔离 Go 测试。实际运行版本、授权来源装配和 SDK 能力未取证。负责人需独立核对候选版本与运行版本、现有主对话读取身份和账户绑定是否属于上述持久负责人路径。若实际为限时委托，需确认当前主体、作用域、代次、期限及撤销状态。无法确认时保留拒绝，不能依靠 preflight 补权。
- 每页会重新核实授权与 Git 登记。旧任务若缺少正确分支或登记，可能在此处被拒绝。负责人需核对现有绑定和仓库登记的一致性。分页仍限同一回合的一条连续读取，换卡从零开始。
- `readOwnerEvidence` 也用于裁决时复算。负责人需独立复测快照失效及原有验收门槛。此处的 snapshot 只证明读到末页，不构成验收、合并或上线决定。
