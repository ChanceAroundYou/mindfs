# #313 项目主对话读取负责人证据

**本地结论**　基线把项目主对话标识和工作台账户标识当成同一种 ID，误拒了已核实的工作台负责人。两张合成卡均在首屏复现，修复后分别按顺序读完 3 页和 4 页，各自重读得到相同的 snapshot。结果供项目负责人独立复核。#300、#304 仅提供症状，实际委托、部署版本和拒绝位置仍未知。

## 任务树合并版本比对

复核项 `pact-a70618216f7a17e2693ebc3461894ace`。本次起始 HEAD 即任务树合并提交 `431a45d5`。它与隔离实测候选 `6a6a7182` 的 `server` 子树相同。完整差异只含本报告和逐项测试记录。排除这两个具体文件后，全仓库差异为空。本次只核对 Git 对象，沿用下节候选测试结果。

以下为修改报告前在 #313 独立工作树根目录执行的命令和输出。每条命令后记录退出码。带 `--exit-code` 的比对没有输出文件名且退出 0，表示所比较的内容相同。

```text
$ git status --porcelain=v1 --branch --untracked-files=all
## task-313-6459102b
exit=0
$ git rev-parse HEAD
431a45d5f8e090189d0cb6ad59a366e47ac07ba0
exit=0
$ git show -s --format='%H %P' 431a45d5f8e090189d0cb6ad59a366e47ac07ba0
431a45d5f8e090189d0cb6ad59a366e47ac07ba0 6a6a71824467201c67408c786580dc399ba2f75e 4636b091550cbc5aac15a7399630599e6047e2f7
exit=0
$ git rev-parse 6a6a71824467201c67408c786580dc399ba2f75e:server 431a45d5f8e090189d0cb6ad59a366e47ac07ba0:server HEAD:server
37b0f289209c835a61b20f6fa5098dac6f669bf8
37b0f289209c835a61b20f6fa5098dac6f669bf8
37b0f289209c835a61b20f6fa5098dac6f669bf8
exit=0
$ git diff --name-status 6a6a71824467201c67408c786580dc399ba2f75e 431a45d5f8e090189d0cb6ad59a366e47ac07ba0
A	docs/analysis/project-router-owner-evidence-verification-tests.txt
M	docs/analysis/project-router-owner-evidence-verification.md
exit=0
$ git diff --exit-code --name-status 6a6a71824467201c67408c786580dc399ba2f75e 431a45d5f8e090189d0cb6ad59a366e47ac07ba0 -- . ':(exclude)docs/analysis/project-router-owner-evidence-verification.md' ':(exclude)docs/analysis/project-router-owner-evidence-verification-tests.txt'
exit=0
$ git diff --exit-code --name-status 431a45d5f8e090189d0cb6ad59a366e47ac07ba0 HEAD
exit=0
$ git diff --exit-code --name-status 6a6a71824467201c67408c786580dc399ba2f75e HEAD -- . ':(exclude)docs/analysis/project-router-owner-evidence-verification.md' ':(exclude)docs/analysis/project-router-owner-evidence-verification-tests.txt'
exit=0
```

### 旧式负责人登记的复核路径

- `server/internal/mindfs/project_pilot_control.go:138–191` 和 `server/internal/mindfs/project_pilot_store.go:72–98` 区分持久负责人登记与限时登记。前者的 `ownerRevision` 为正且无到期时间，旧式限时登记的 `ownerRevision` 为零且保留到期时间。
- `server/internal/mindfs/project_owner_legacy.go:24–46` 调用 `server/app/project_dialog_grant.go:302` 的 `ProjectOwnerAccess` 核实当前工作台账户。`server/internal/mindfs/project_dialog_action.go:107–155` 和 `server/internal/mindfs/project_pilot_preflight.go:121–136` 可据此显示旧式登记具备资格并隐藏到期时间。该显示不会改写持久登记。
- `server/internal/mindfs/project_closeout_owner_evidence.go:311–344` 在两个身份 ID 不同时仍要求 `ownerRevision > 0` 且无到期时间。因此即使预检显示 eligible，旧式限时登记也无法通过这条双身份核验。相关对照见 `server/internal/mindfs/project_owner_access_test.go`、`server/internal/mindfs/project_owner_policy_test.go` 和 `server/internal/mindfs/project_closeout_owner_binding_test.go`。真实卡的登记类型尚未核实。

### 实际恢复状态

据项目负责人回执，2026-12-28 18:11–18:13（UTC+08:00）主对话按 #300、#304、#313 各自当前 Run 请求 `owner_evidence`，三卡均返回 `router read boundary unauthorized`。#300 预检为 bound、eligible、active。负责人在项目 main 的 `b0d0583b` 未见本修复中的 `ownerRevision` 检查。

上述现场信息来自负责人，本节点未访问真实卡或运行服务。Git 比对仅确认任务树合并版本保留了隔离实测代码。现场拒绝原因与运行版本仍待负责人独立核实，现有证据不能确认候选已部署或读取已恢复。

## 干净候选复测

实测 HEAD 为 `6a6a71824467201c67408c786580dc399ba2f75e`。2026-12-28 09:18:15 至 09:19:41 UTC，三组测试全部退出 0。按包路径和完整测试名去重，**19 个顶层测试和 91 个子测试通过，失败 0，跳过 0**。应用层缺委托测试只选取 `未授权不触发` 子项。

[逐项测试记录](project-router-owner-evidence-verification-tests.txt) 收录关键实现、入口和测试的 Git blob、隔离命令、退出码、所有结果原行及两次读取的完整 snapshot。日志保留 Go 输出中的父子层级和包名，过滤账户、路径及服务初始化信息。复核时使用记录中的 `[Commands]` 段，三组均以 `-count=1` 禁用测试结果缓存。测试前和全部测试结束后均在同一个干净 HEAD，随后仅补写本报告及记录。

```text
$ git rev-parse HEAD
6a6a71824467201c67408c786580dc399ba2f75e
$ git status --porcelain=v1 --branch --untracked-files=all
## task-313-6459102b
$ git show -s --format='%H %T %P %s' HEAD a76ed4f0c566434666ca5db7c20a010b7a59a7c7
6a6a71824467201c67408c786580dc399ba2f75e 1e0225718d54435990a06165d3af29019d667b33 94ab4bc7fe88cae9b5e191b132f6e03bc3356e09 a76ed4f0c566434666ca5db7c20a010b7a59a7c7 Merge branch 'task-313-6459102b'
a76ed4f0c566434666ca5db7c20a010b7a59a7c7 1e0225718d54435990a06165d3af29019d667b33 94ab4bc7fe88cae9b5e191b132f6e03bc3356e09 fix: 核实工作台负责人绑定并沿用已授权的任务树读取证据
$ git diff --exit-code a76ed4f0c566434666ca5db7c20a010b7a59a7c7 HEAD; echo "diff_exit=$?"
diff_exit=0
$ git rev-parse HEAD:server
37b0f289209c835a61b20f6fa5098dac6f669bf8
```

候选和实现提交的完整 tree 相同。单文件可用 `git rev-parse 6a6a71824467201c67408c786580dc399ba2f75e:文件路径` 对照附件中的 `[Git blobs]`。

| 组 | 实测范围 | 退出码 | 顶层 | 子测试 | PASS 原行 | FAIL | SKIP |
|---|---|---:|---:|---:|---:|---:|---:|
| A | 双卡入口、主树身份矩阵 | 0 | 2 | 15 | 17 | 0 | 0 |
| B | 应用层缺委托 | 0 | 1 | 1 | 2 | 0 | 0 |
| C | Kanban 定向回归 | 0 | 17 | 90 | 107 | 0 | 0 |

A 和 C 重复运行了 `mindfs/server/internal/mindfs` 下的 `TestProjectOwnerEvidenceReadBinding` 及其 15 个子测试。共 126 条结果，扣除 16 条重复后为 110 条。包级 `PASS` 和 `ok` 行不计数。以下命令从附件逐行复算，按每个包末尾的 `ok` 行归属测试。

```bash
awk '
/^\[[ABC]\]$/ {group=$0}
/^[[:space:]]*--- (PASS|FAIL|SKIP):/ {
    if ($2=="PASS:") {passed[group]++; names[++n]=$3}
    else if ($2=="FAIL:") failed[group]++
    else skipped[group]++
}
/^(ok|FAIL)[[:space:]]/ {
    for(i=1;i<=n;i++) {
        if (seen[$2,names[i]]++) repeats++
        else {unique++; if (names[i] !~ /\//) top++}
    }
    n=0
}
END {
    split("[A] [B] [C]", groups, " ")
    for(i=1;i<=3;i++) {
        g=groups[i]; print g, passed[g], failed[g]+0, skipped[g]+0
    }
    print "repeated",repeats,"unique",unique,"top",top
}' docs/analysis/project-router-owner-evidence-verification-tests.txt
```

```text
[A] 17 0 0
[B] 2 0 0
[C] 107 0 0
repeated 16 unique 110 top 19
```

**双卡首读和重读原行**　A 组依次按各自的 `next_offset` 读到末页，核对完整内容、任务、Run 和提交。首读及重读均使用本轮临时仓库。

```text
    project_owner_evidence_test.go:243: task-amber pages=3 bytes=35590 snapshot=d9fa53456b2576da0c3293e112ecb2e3baadeb182941f692b9bb2e18b4c9c84d
    project_owner_evidence_test.go:243: task-violet pages=4 bytes=37190 snapshot=5f194dabedda6c75e01ace50b4647cbac7c152218de87ff18c268d203fda2e4a
    project_owner_evidence_test.go:247: task-amber pages=3 bytes=35590 snapshot=d9fa53456b2576da0c3293e112ecb2e3baadeb182941f692b9bb2e18b4c9c84d
    project_owner_evidence_test.go:247: task-violet pages=4 bytes=37190 snapshot=5f194dabedda6c75e01ace50b4647cbac7c152218de87ff18c268d203fda2e4a
```

### 复核入口和依赖

- 从 [project_observation.go](../../server/internal/mindfs/project_observation.go#L197) 的 `projectInspect` 进入，第 222 行解析回合读取目标，第 251–255 行检查任务、Run 选择器和逐卡资格并调用 `pages.inspect`。第 414 行的 `projectPreflight` 只展示状态。
- 回合与绑定依次核对 `project_dialog_read.go:167`、`project_dialog_action.go:107`、`project_multi.go:57` 和 `project_pilot_store.go:72`。应用层核对 `server/app/workspace_build.go` 的来源装配及 `server/app/project_dialog_grant.go:138,302` 的授权解析与账户核实。
- [project_closeout_owner_evidence.go](../../server/internal/mindfs/project_closeout_owner_evidence.go#L33) 第 33、88、311 行分别处理分页、证据和绑定。工作树及读取边界依赖 `project_closeout_evidence.go:141`、`project_read_scope.go:91`、`router_read_boundary.go:138`。裁决复算入口为 `project_closeout_owner_decision.go:114`。
- 双卡断言见 `server/app/project_owner_evidence_test.go`，身份矩阵见 `server/internal/mindfs/project_closeout_owner_binding_test.go`。原有主树夹具和验收门槛回归见 `project_closeout_owner_decision_test.go` 与 `project_closeout_owner_audit_test.go`。未写目录的 Go 文件均在 `server/internal/mindfs/`。

## 原始基线与复现范围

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
2. `server/internal/mindfs/project_dialog_read.go` 的 `projectDialogToolSpecs` 绑定回合并动态核对项目、根路径、有效期和能力。`project_observation.go` 的 `projectInspect` 先检查回合读取目标、唯一任务和逐卡资格。`projectPreflight` 只展示状态。资格缺失会返回 `ErrProjectDialogActionNotPiloted`，错误 Run 在 `ownerEvidencePages.inspect` 返回 `ErrProjectCutoverTargetMismatch`。
3. `server/app/project_dialog_grant.go` 的 `resolveMandate` 核对索引、本地归属及决定版本。已核实的本地工作台负责人有既存的负责人读取路径，解析返回的 ActorID 为主对话 OwnerID，即 `project-main`。`server/internal/api/http_project_workspace.go` 和 `http_project_pilot_control.go` 调用 `BindProjectTask` 时使用 `ApprovalUser()`，持久登记的是工作台账户。应用层 `ProjectOwnerAccess` 能核实这两种身份的关系。非负责人缺少必要委托时，解析器直接拒绝。
4. `project_closeout_owner_evidence.go` 基线第 322 行在 `ownerReadBinding` 因 `pilot.ActorID != grant.ActorID` 返回 `ErrRouterReadUnauthorized`，早于选树、读取差异和分页。原 `project_closeout_owner_decision_test.go` 的 `ownerFixture` 把静态读取者设为 `ApprovalUser()`，因此原用例通过。新增主树对照仅切换为经核实的双身份模型也能复现。卡数、工作树位置和相同代次均非触发此错误的必要条件。

## 基线至实现提交的差异和拒绝边界

| 文件 | 变化 |
|---|---|
| `server/internal/mindfs/project_closeout_owner_evidence.go` | 复用同一个实时来源核实身份，把已授权目标传给差异读取 |
| `server/app/project_owner_evidence_test.go` | 双卡真实入口、分页、重读、错卡、版本及工作树检查 |
| `server/internal/mindfs/project_closeout_owner_binding_test.go` | 主树身份对照及回合内失效矩阵 |
| `docs/analysis/project-router-owner-evidence-verification.md` | 本报告 |

两个 ID 不同时，须同时满足动态来源确认 WorkspaceOwner、主对话负责人和读取者均为 project-main、根与版本匹配、无期限的持久负责人登记、登记账户等于当前工作台账户，以及同一来源再次通过 `ProjectOwnerAccess`。新路径将账户和 ownerRevision 纳入摘要。同 ID 的原有绑定摘要保持不变。限时委托仍要求身份一致。读边界继续验证能力和期限，任务树复用 `project_read_scope.go` 的 `projectWorktreeTarget` 检查根内路径、符号链接、Git 登记和分支。差异读取直接使用该目标。声明独立树但缺树或错绑时拒绝。

- 两卡按返回的 `next_offset` 逐页请求，校验字节连续、task、Run、revision、commit、完整标记行数和无他卡标记。中途无 snapshot，末页无下一游标，重读逐卡一致。不同夹具的临时路径和提交会变，摘要只在同一夹具内比较。
- 跨卡续页、跳一字节、首屏后修改 Run 版本均返回 `ErrProjectActionSubmitConflict`。任务登记撤销、错 Run、登记分支与 Git 不符分别命中未试点、目标不符、`WORKTREE_NOT_BOUND`。拒绝均检查返回内容为空。
- 主树矩阵覆盖 2 个成功对照及 13 个拒绝场景，含账户错配、错误主身份、缺负责人证明、静态声明、临时登记、限时委托错配、过期、撤销、动态来源消失、重签、委托决定版本变化、根实例变化、能力失效。矩阵使用合成动态来源。另跑应用层缺委托用例核对实际解析路径。

## 实现阶段的复现和复测（历史记录）

Go 1.26.5，仓库根目录，用户数据盘上建立隔离夹具目录。以下命令以本卡提交的测试为准。摘录保留测试输出原行，省略夹具初始化日志。所有测试均禁用 Go 测试结果缓存。

```bash
d=$(mktemp -d "$HOME/.cache/mindfs-313.XXXXXXXX")
isolated_go() {
  env -i PATH="$PATH" HOME="$d" TMPDIR="$d" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPROXY=off GIT_CONFIG_NOSYSTEM=1 go "$@"
}
isolated_go test -count=1 ./server/app ./server/internal/mindfs -run '^(TestLCProjectPilotRootRegistration|TestProjectOwnerDecisionReproduction)$' -v
```

基线既有对照通过，2 个顶层测试，另有 3 个子测试。

```text
--- PASS: TestLCProjectPilotRootRegistration (0.27s)
ok  	mindfs/server/app	0.624s
--- PASS: TestProjectOwnerDecisionReproduction (0.98s)
ok  	mindfs/server/internal/mindfs	1.304s
```

先仅新增测试，运行下列命令。基线退出 1，两个顶层测试失败，15 个子测试中 14 通过，1 失败。

```bash
isolated_go test -count=1 -v ./server/app ./server/internal/mindfs -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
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
FAIL	mindfs/server/internal/mindfs	8.311s
```

修复后用 overlay 仅替换回基线实现，保留测试与工作树不变。再次退出 1。

```bash
base=94ab4bc7fe88cae9b5e191b132f6e03bc3356e09
file=server/internal/mindfs/project_closeout_owner_evidence.go
git show "$base:$file" > "$d/baseline.go"
printf '{"Replace":{"%s":"%s"}}\n' "$PWD/$file" "$d/baseline.go" > "$d/overlay.json"
isolated_go test -overlay="$d/overlay.json" -count=1 -v ./server/app ./server/internal/mindfs -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
```

```text
    project_owner_evidence_test.go:243: task-amber owner_evidence offset=0: router read boundary unauthorized
    project_owner_evidence_test.go:243: task-violet owner_evidence offset=0: router read boundary unauthorized
FAIL	mindfs/server/app	0.951s
    project_closeout_owner_binding_test.go:86: verified owner: router read boundary unauthorized
FAIL	mindfs/server/internal/mindfs	4.850s
```

移除命令行 overlay 后重跑，退出 0，两个顶层测试和 15 个子测试全部通过。

```bash
isolated_go test -count=1 -v ./server/app ./server/internal/mindfs -run '^TestProjectOwnerEvidence(Workspace|ReadBinding)$'
```

```text
    project_owner_evidence_test.go:243: task-amber pages=3 bytes=35590 snapshot=95654379b99671709aaa6590c92e9e1341448cb28249556e1d46abe0cd44d561
    project_owner_evidence_test.go:243: task-violet pages=4 bytes=37190 snapshot=c7ae0cce5fa726e6f4edc525baee44ed0e38f75ced9480672ed044f34786dc3a
    project_owner_evidence_test.go:247: task-amber pages=3 bytes=35590 snapshot=95654379b99671709aaa6590c92e9e1341448cb28249556e1d46abe0cd44d561
    project_owner_evidence_test.go:247: task-violet pages=4 bytes=37190 snapshot=c7ae0cce5fa726e6f4edc525baee44ed0e38f75ced9480672ed044f34786dc3a
--- PASS: TestProjectOwnerEvidenceWorkspace (2.05s)
ok  	mindfs/server/app	2.369s
--- PASS: TestProjectOwnerEvidenceReadBinding (3.56s)
ok  	mindfs/server/internal/mindfs	3.879s
```

定向回归包含原有负责人决策、分页、复核、读取回合和缺委托测试。`all_pass` 包含顶层和子测试。与修复后双包命令按名称去重共 **19 个顶层测试、110 条 PASS 测试记录**，无失败或跳过。

```bash
set -o pipefail
isolated_go test -count=1 -v ./server/app -run '^TestLCProjectDialogGrantLifecycle$/^未授权不触发$' | awk '/^--- PASS:/ {top++} /--- PASS:/ {all++} /--- (FAIL|SKIP):/ {bad++; print} /^(ok[[:space:]]|FAIL|PASS$)/ {print} END {printf "top_pass=%d all_pass=%d fail_or_skip=%d\n",top,all,bad}'
isolated_go test -count=1 -v ./server/internal/mindfs -run '^Test(ProjectOwner(Decision.*|EffectiveAccess|EvidenceReadBinding)|Audit(Unknown.*|MergedToolFailureOwnerDecision)|LCDialogReadTurn|ProjectCapabilitiesMixedOwnerAndDelegation)$' | awk '/^--- PASS:/ {top++} /--- PASS:/ {all++} /--- (FAIL|SKIP):/ {bad++; print} /^(ok[[:space:]]|FAIL|PASS$)/ {print} END {printf "top_pass=%d all_pass=%d fail_or_skip=%d\n",top,all,bad}'
```

```text
PASS
ok  	mindfs/server/app	0.560s
top_pass=1 all_pass=2 fail_or_skip=0
PASS
ok  	mindfs/server/internal/mindfs	60.985s
top_pass=17 all_pass=107 fail_or_skip=0
```

## 风险与上线前待核

- 本次验证限于隔离 Go 测试。实际运行版本、授权来源装配和 SDK 能力未取证。负责人需独立核对候选版本与运行版本、现有主对话读取身份和账户绑定是否属于上述持久负责人路径。若实际为限时委托，需确认当前主体、作用域、代次、期限及撤销状态。无法确认时保留拒绝，不能依靠 preflight 补权。
- 每页会重新核实授权与 Git 登记。旧任务若缺少正确分支或登记，可能在此处被拒绝。负责人需核对现有绑定和仓库登记的一致性。分页仍限同一回合的一条连续读取，换卡从零开始。
- `readOwnerEvidence` 也用于裁决时复算。负责人需独立复测快照失效及原有验收门槛。此处的 snapshot 只证明读到末页，不构成验收、合并或上线决定。
