# #297 项目交付复核的运行归属、截止时间与输出校验

## 2026-12-28 本机主控已切换至 #297 合入版本

**2026-12-28 00:55:01（UTC+08:00）复验，用户级 `mindfs` 正在运行 `491288cf`。** 00:51:50 重启前核对时，安装文件已更新，旧进程 PID `536340` 仍运行 `ffd335c7`。交接日志记录 00:52:20 发起一次用户级重启，00:52:25 新进程 PID `807461` 启用，00:52:32 核验通过。系统级服务保持 `inactive/disabled`。

- 新进程为 `active/running`，监听 `127.0.0.1:7331`。CLI 返回 `controller` 和 `v0.5.7-6000-1015-g491288cf`，可读取项目根 `mindfs`。
- 运行映像的 `vcs.revision=491288cfc1e6392a5791a1864ac8f7bc8ebf8e61`，`vcs.modified=false`。映像与安装文件同 inode，二者及主根构建产物的 SHA-256 均为 `747cb4614db4aaf68bea9bf9b0363e0865aae70fa127a2379921d31a0ebd2d47`。

本地 `main` 从 `fcf6c382` 合入 `db5d4a03`，生成 `491288cf`。合入前，双根共库夹具在旧主线复现误写 `unknown` 和错投。候选版本中异根查得 `not_requested`，原根保持 `running`，完成后仅向原根通知一次。5 项竞态测试各通过两轮。合入后 45 项定向回归、全量 Go 测试、TypeScript 检查、定制清单门禁和构建通过，Vitest 1,592 项通过、6 项跳过。SDK 使用回环假服务。此次切换未发起真实复核重试，不能据此判定交付通过。

在本机项目主根只读复验（下文运行版本记录为切换前的历史现场）。

```sh
date -Is
journalctl --user -u mindfs-deploy-restart.service --since '2026-12-28 00:51:00' --until '2026-12-28 00:53:00' -o cat --no-pager | grep -E 'One authorized|PASS [0-9]|exit='
systemctl --user show mindfs -p MainPID -p ActiveEnterTimestamp -p ActiveState -p SubState
systemctl show mindfs -p ActiveState -p UnitFileState
pid=$(systemctl --user show mindfs -p MainPID --value)
stat -Lc '%d:%i' "/proc/$pid/exe" "$HOME/.local/bin/mindfs"
ss -Hlnpt 'sport = :7331'
"/proc/$pid/exe" --version
go version -m "/proc/$pid/exe" | grep 'vcs\.'
git rev-parse 491288cf
sha256sum "/proc/$pid/exe" "$HOME/.local/bin/mindfs" ./mindfs
mindfs status --json | jq '{role,addr,version}'
mindfs root list --json | jq -e '.[] | select(.id=="mindfs" and .root_path==env.PWD) | .id'
```

## 23 时五条复核为何提前变为 unknown

**同一个主控进程按根扫描共享任务库时，把其他根仍在执行的复核判成了失联，并向错误的根投递了结果。** 五条原动作在写入 `unknown` 后都留下了复核输出。输出的 `findings` 元素均为对象，按字符串数组契约仍会失败。这五张卡的原回执均不能作为验收依据。

### 现场对账

2026-12-27 北京时间。授权取 `project_authorized_actions.recorded_at`，会话创建取对应 `sessions.created_at`，误写取 `project_delivery_reviews.updated_at`，产出取该复核的 agent 行时间戳。表中截取毫秒。回执表没有独立的启动时间，原 `running` 写入位于授权与会话创建之间。

| 卡 / Run | 原 action | 授权 | 会话创建 | unknown | 产出 |
|---|---|---|---|---|---|
| #300 / `run-54a0922bbe3d46e4` | `pact-9d81110221901d0bfe28d1ba5ce73169` | 23:07:16.004 | 23:07:16.049 | 23:07:32.040 | 23:07:57.479 |
| #301 / `run-e6fcdbfd9533b89d` | `pact-dec0d0a71a7dece1a8a7555b2c2dd64a` | 23:12:25.701 | 23:12:25.748 | 23:12:29.157 | 23:13:18.848 |
| #307 / `run-32ff934551846c05` | `pact-b444c83a4a48446de6f7d242ec34881b` | 23:14:18.020 | 23:14:18.063 | 23:14:29.721 | 23:15:35.843 |
| #306 / `run-80635b1e3a548e4c` | `pact-09a5faf57ec1f934b15f8c5d1a7b4f78` | 23:14:42.794 | 23:14:42.842 | 23:14:59.879 | 23:16:06.018 |
| #298 / `run-724280019752b3c2` | `pact-917200000b7d82911b71f53a928df090` | 23:15:44.021 | 23:15:44.070 | 23:16:00.218 | 23:17:29.292 |

每条 action 都有一次 `review` 授权。五条回执均为 `unknown after restart`、`notified=1`、零条 findings。按原任务及 `user_activity_id='project-review:'+action_id` 查到各一条结果事件，状态值均为 `unknown`，Run 一致，**五条事件的 root_id 均与任务不同**。事件创建比误写晚 1.1–1.9 毫秒，核对时均为 `pending`。这里的 notified 只表明事件已写入。按 `projectReviewSessionKey` 从原 action 派生会话键并核对 task_id，仅对这五个复核的最终文本块统计 JSON 字段类型，未摘录正文。

主控用户单元在 23:05:13 完成交接。旧 PID 4094471 最后记录在该秒的 285 毫秒，新 PID 536340 首条记录在 332 毫秒。此后至 23:18 的服务日志中只有后者，InvocationID 为 `1558d6677906424e9169c5298aaddcb9`，运行映像 `ffd335c7`，`NRestarts=0`。23:20–23:29 只读检查时，任务库仅见该 PID 持有，主库文件有三个打开的描述符。现场没有故障期间重启或并行服务实例的证据。描述符快照不能排除历史短连接。

```sh
systemctl --user show mindfs -p MainPID -p ExecMainStartTimestamp -p ActiveEnterTimestamp -p NRestarts
pid=$(systemctl --user show mindfs --value -p MainPID)
go version -m /proc/"$pid"/exe | grep vcs
fuser -v ~/.config/mindfs/task-kanban.db
ls -l /proc/"$pid"/fd | grep -c '/task-kanban.db$'
journalctl --user -u mindfs --since '2026-12-27 23:05:13' --until '2026-12-27 23:18' -o json --no-pager |
  jq -r 'select(._COMM=="mindfs") | [._PID,._SYSTEMD_INVOCATION_ID,.__REALTIME_TIMESTAMP] | @tsv' |
  awk '{k=$1" "$2; if(!(k in first))first[k]=$3; last[k]=$3} END {for(k in first)print k,first[k],last[k]}'
```

### 复现与修正

生产的 `taskDBPath` 让各根的 TaskStore 打开同一个数据库。测试默认按路径分库，容易漏掉这条路径。`RunTaskWakes` 启动时逐根扫描，此后每 30 秒补扫，收到变更也会提前扫描。旧的 `recoverOrphanReviews` 取全库 running，却用扫描根和 action 查进程内登记。另一根查不到登记，随即写 unknown。通知也扫全库，用扫描根创建事件。原执行器只允许从 running 写终态，故其实际结果无法再落入回执。旧的状态查询和同号重放也会把本地未登记当成失联。

隔离回归用两个根、两个连接和同一临时库。模拟复核读完文件后停在返回前，另一根扫描并查询，再同号重放并放行。修复前得到 `foreign=unknown owner=unknown final=unknown calls=1 events=1 correct-root=0`，刚写入但未在本进程登记的另一条记录也被直接改成 unknown。

- 扫描、状态查询、恢复写入和待发通知通过 `tasks.root_id` 核对归属。修复后异根查询为 `not_requested`，原根保持 `running`，完整复核后为 `passed`，执行一次，正确根一条通知。已完成待发和过期未完成的记录均不会被其他根取走。
- 状态查询和后台共用失联判据。本地仍在执行时保留 running。缺少本地登记时，沿用 `completionVerifierStaleAfter`，从 running 时间戳起超过 12 分钟才转 unknown，包含 10 分钟总预算及 2 分钟收尾。真实崩溃后可能要等到该窗口结束后的下一次查询或扫描。该判据依赖有效时间戳和正常系统时钟，无法解析的时间戳保留原状。写入同时匹配原 action、running、所见时间戳和根，查询端重读最新回执。迟到扫描不能覆盖新时间戳或已写终态。失联夹具三次扫描仅产生一条通知。
- 只有成功插入唯一 action 的调用启动复核。重放核对任务、Run、修订、图摘要、选型和基线，不改写原结果。旧 action 不取代最新回执，重复执行次数为零。复核工具、逐页读取、证据重读、验收和重试审批条件保持不变。

### 本卡验证与最小启用

本卡保留 `e1c50acb`、`a583640c`、`4b490b3a`。原任务树三包定向回归通过，SDK 指向回环假服务。五项归属和恢复测试在竞态检测下连续两轮通过。清单门禁按已提交文件计算，提交后执行。主线组合方法见下文。

```sh
GOMAXPROCS=3 go test -count=1 -v -run '^(TestProjectReview.*|TestProjectDeliveryReview.*|TestProjectOrphanRecoveryWithoutInspect|TestProjectDirect.*(Review|Closeout).*|TestProjectNonfileReviewCloseout|TestProjectOwnerReplyReviewNeedsUser|TestProjectCloseout.*|TestLCProjectCloseout.*|TestScopedDeliveryBaseline|TestIdleWatchdog.*|TestRouterTurnOutputSchemaIsolation|TestRouterWindowIsLastRequestNotAggregate|TestAllGoFilesStayBelowTheHardLine|TestCodexTaskRouterVerifierScope|TestRouterExchange(ActivityWithoutDuplicateText|EarlyNotifications))$' ./server/internal/mindfs ./server/internal/api ./server/internal/agent/codex
GOMAXPROCS=3 go test -race -count=2 -run '^TestProject(DeliveryReviewRecoveryIsUnknown|ReviewSharedDatabase|ReviewRecoveryAndOutboxStayInRoot|OrphanRecoveryWithoutInspect|ReviewReceiptStopsRepeatedWork)$' ./server/internal/mindfs
make check-upstream
```

启用仅涉及主控后端。将本卡增量并入目标版本，保留主线窗口统计与本卡输出约束，经发布与服务生效授权后按项目流程更新并核对实际进程版本。无需迁库或改写历史回执。旧进程仍会执行旧的扫描逻辑，切换前应确认没有在途复核，避免新旧进程混用同库。五条 unknown 保持原状。确需复核时，由负责人重新核对最新快照及原回执，按现有 `retry_of` 和新审批规则处理。不能从历史文本自动恢复通过或自动重试。

## #296 原始超时诊断


**#296 在 2026-12-27 20:14:06（+08:00）报错时，主控运行的服务没有包含项目复核超时修复。** 处理该回合的进程运行 `be4865b2`，将 90 秒空闲预算同时用作整个复核的硬上限。修复 `9c3501f4` 已进入交付代码基线 `30638c2a`，但没有进入该运行映像。现场最符合旧外层截止触发，置信度高。没有逐事件时间线，无法判定截止前读到了哪一页，或换用新版本后这次复核是否会通过。

## 上线前核对与复核协议

**23:05 启用的服务已有总时限修复，尚未包含 #297 的输出协议和归属修复。** 2026-12-27 23:05:44（+08:00）只读核对用户单元与运行进程的 Go VCS 元数据。服务于 23:05:13 启用，映像和当时的 `main` 均为 `ffd335c7`，`vcs.modified=false`。源提交时间 22:55:21，映像写入时间 22:59:49，精确编译时间未知。22:19:57 的上一次核对记录为 `be4865b2`，当时的进程于 20:54:42 启用。

| 比较点 | 复核能力与差异 |
|---|---|
| 共同基线 `30638c2a` | 已含 `9c3501f4`，总时限 10 分钟，空闲 90 秒 |
| 运行版本 `ffd335c7` | 从共同基线新增 18 个提交，项目复核解析器与基线相同，Codex Router 未传 `outputSchema` |
| 本卡 `e1c50acb`、`a583640c` | 前者严格解析并保留重读截止原因，后者只在项目复核回合发送严格 schema。两者均在任务分支，均未进入上述映像 |

本卡基线的清单缺少 #296 和 #297 两份报告。本次沿用 `ffd335c7` 对 #296 的登记位置，并在 G-WTQ 组登记本报告及归属回归测试。

### 请求如何到达模型接口

根据本卡提供的故障摘要，#297、#299、#301、#302、#305 都曾返回对象式 findings 条目。此处为早期离线对照。上文另列 23 时五个指定动作的只读核对结果。旧解析器要求字符串，合法 JSON 也会因条目类型不匹配而解码失败。`e1c50acb` 给出了明确的文字要求，但没有设置生成端的格式约束。离线抓取证实两次请求均带有对应的 developer 消息，均缺少严格的 `text.format`。

1. `project_delivery_review.go` 为一次 `RunRouterTurn` 派生上下文，携带固定 JSON Schema。必填且只允许 `verdict`、`findings`、`missing`，结论为枚举，两个列表的元素均为字符串。该上下文由项目复核入口创建，无须根据会话名、模型名或消息内容判断。
2. `api/router_runtime.go` 经过 `SplitRouterPromptForRuntime`、只读会话绑定和空闲看门狗，把指令和上下文交给 `usecase.SendMessage`。专用 Codex Router 使用 `router_session.go` 的一次性 app-server 会话。`router_rpc.go` 在 `thread/start` 发送开发者指令，在 `turn/start` 发送 `outputSchema`。普通 Router 没有这个字段。
3. 实测 Codex CLI 0.177.4 将其转成 Responses 的 `text.format.type=json_schema`、`strict=true` 和完整 schema。`router_provider.go` 经 `routerModelRequest` 校验并重建工具列表后仍保留输出约束。测试同时核对首包及工具返回后的续包。输出约束独立于工具参数的 strict 设置。
4. 提供方是否支持并执行约束仍取决于目标环境。即使模型无视 schema，本地仍逐项检查重复键、空白值、缺口和证据覆盖。格式错误不会自动降级或发起第二次复核。

### 离线前后对照

从本分支根目录执行，依赖 Go 1.26.5、Python 3、Git 和本地 Codex CLI。用临时工作区、临时数据库及回环 Responses 假服务。模型及推理档位沿用测试夹具，仅核对透传。缺少 CLI 时 SDK 测试会跳过，不能据此判断发包已通过。

先保持当前测试不变，用 Go overlay 将三个生产文件映射回 `e1c50acb`。预期命令失败，本次仅首包和续包的严格 schema 断言失败，均为 `Strict:false Schema:<nil>`。

```sh
D=$(mktemp -d)
python3 - "$D" <<'PY'
from pathlib import Path
import json, subprocess, sys
d = Path(sys.argv[1])
replacements = {}
for path in ['server/internal/mindfs/project_delivery_review.go',
             'server/internal/agent/types/turn.go',
             'server/internal/agent/codex/router_rpc.go']:
    out = d / Path(path).name
    out.write_bytes(subprocess.check_output(['git', 'show', 'e1c50acb:' + path]))
    replacements[str(Path(path).resolve())] = str(out)
(d / 'old.json').write_text(json.dumps({'Replace': replacements}))
PY
GOMAXPROCS=3 go test -count=1 -overlay "$D/old.json" -run '^TestProjectDeliveryReviewCodexSDK$/^valid$' ./server/internal/api
```

当前实现的定向回归命令如下。

```sh
GOMAXPROCS=3 go test -count=1 -v -run '^(TestProjectDeliveryReviewCodexSDK|TestRouterTurnOutputSchemaIsolation|TestAllGoFilesStayBelowTheHardLine|TestCodexTaskRouterVerifierScope|TestProjectReviewOutput)$' ./server/internal/agent/codex ./server/internal/api ./server/internal/mindfs
```

三个包均通过。SDK 的 9 个场景均实际执行。每例恰好一次复核回合，包含一次取工具请求和一次携带工具结果的续包。同号重放后，持久回执逐字段相同，假服务累计请求数仍为 2。基线不匹配时请求数为 0。RPC 对照另验普通回合没有 schema。

| 假服务返回或证据状态 | 最终回执 |
|---|---|
| 合法字符串数组且读完文件 | `passed`，保留原证据 |
| 对象条目、单个字符串、混合数组 | `failed`，指出 findings 必须是字符串数组 |
| 缺少 missing、声明 pass 但有缺口、重复 verdict | `failed`，分别指出缺字段、缺证或重复字段 |
| 只读前三字节、漏读依赖 | `failed`，指出未完整读取的文件 |

### 与运行版本的离线兼容性

本次在 `task-297` 修复后的工作树上，将主线 `ffd335c7` 相对共同基线新增的 25 个和修改的 27 个 Go 文件映射到树内临时目录。唯一双方都改过的 Go 文件是 `router_rpc.go`，三方合并后保留主线的上下文窗口统计和本卡的输出约束。另在临时目录三方合并清单，确认两份报告各登记一次。其余源码、依赖和测试使用本卡工作树。

2026-12-27 使用 Go 1.26.5 和 Codex CLI 0.177.4 复跑，窗口统计与输出隔离通过，9 个离线 SDK 场景及 5 个归属和恢复测试全部执行并通过。以下命令在已提交的本卡根目录运行，仅使用本地 Git 对象和回环假服务。

```sh
GOMAXPROCS=3 python3 - <<'PY'
import tempfile, subprocess as sp, json
from pathlib import Path
def git(*args):
    return sp.check_output(['git', *args])
base, live = '30638c2a', 'ffd335c7'
def changes(rev):
    return set(git('diff','--name-only',base,rev,'--','*.go').decode().splitlines())
new, delta = changes(live), changes('HEAD')
assert new & delta == {'server/internal/agent/codex/router_rpc.go'}
with tempfile.TemporaryDirectory(dir='.',prefix='.review-297-') as tmp:
    d = Path(tmp).resolve()
    mapping = {}
    manifest = 'docs/upstream-customizations.yaml'
    for path in sorted(new | {manifest}):
        target = d/path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(git('show',live+':'+path))
        if path in delta or path == manifest:
            ancestor = d/'base'
            ancestor.write_bytes(git('show',base+':'+path))
            result = git('merge-file','-p',str(target),str(ancestor),path)
            if path == manifest:
                for name in [b'project-router-296-verification.md',b'project-review-timeout.md']:
                    assert result.count(name) == 1
                print('manifest merged once',flush=True)
                continue
            assert b'outputSchema' in result and b'ContextWindow: r.window' in result
            target.write_bytes(result)
        mapping[str(Path(path).resolve())] = str(target)
    overlay=d/'probe.json'
    overlay.write_text(json.dumps({'Replace':mapping}))
    print(len(mapping), 'Go overlays',flush=True)
    sp.run(['go','test','-count=1','-v','-overlay',str(overlay),'-run',
            '^(TestProjectReviewSharedDatabase|TestProjectReviewRecoveryAndOutboxStayInRoot|TestProjectDeliveryReviewRecoveryIsUnknown|TestProjectOrphanRecoveryWithoutInspect|TestProjectReviewReceiptStopsRepeatedWork|TestRouterWindowIsLastRequestNotAggregate|TestRouterTurnOutputSchemaIsolation|TestProjectDeliveryReviewCodexSDK)$',
            './server/internal/agent/codex','./server/internal/api','./server/internal/mindfs'],check=True)
PY
```

### #305 PNG 取证阻塞

从本地 Git 对象 `454f21ed` 只读提取 `docs/analysis/project-chat-visibility/` 下的两张图，复制到隔离夹具，调用项目复核使用的 `readFileTool`。两张图的首段均含 NUL，`decodeRouterReadText` 返回 `ErrRouterReadBinary`，无法形成从字节 0 到 EOF 的读取记录。`projectReviewReads.verify` 均返回 `not fully read`。若两张图在核验范围内，当前只读链无法完成该复核。结构化输出不能补足媒体证据。

| 文件 | 字节数 | 读取结果 |
|---|---:|---|
| `before.png` | 148106 | 拒绝二进制内容 |
| `after.png` | 89885 | 拒绝二进制内容 |

### 最小启用和回滚条件

- 启用前在目标版本复核清单门禁，并用目标 Codex CLI 跑通上述离线契约。确认目标 Responses 提供方支持严格输出与动态工具共用。获得单独的部署及生效授权后，核对实际进程映像含总时限修复、`e1c50acb`、`a583640c` 和本卡运行归属修复，确认启动时间。已执行审批不再使用。
- 若目标适配器丢弃 schema、提供方拒绝请求或普通回合受到影响，暂停新的正式复核。经授权只撤回 `a583640c` 的协议增量，保留 `e1c50acb` 的严格解码与超时诊断，并核验进程版本。无数据库迁移，既有回执保持原状。回滚后仍可能收到对象式条目，必须维持拒绝误通过的检查。

## 事发现场与版本

下列时间均为 2026-12-27，时区 +08:00。Run `run-fc5d81e252647615`、动作号、基线和 2 个交付文件、35 个范围文件来自 #297 任务说明。下表沿用 #297 原 diagnose 节点留存的事发取证记录。恢复时以 Git 对象复核版本差异和祖先关系，并重算动作号对应的会话键。表中进程状态限于原取证时点。

| 时间 | 证据 | 结论 |
|---|---|---|
| 18:56:35 | 运行映像的 Go VCS 元数据 | `be4865b2c02c7f3222cd4c9700147ffcbb851ee1`，`vcs.modified=false`，`vcs.time=2026-12-27T10:56:35Z` 是源提交时间 |
| 19:00:57.917363022 | 主仓库构建产物 `/home/xiaokubao/projects/mindfs/mindfs` 的 mtime | 与进程映像同 SHA-256、同 Go build ID。安装路径 `~/.local/bin/mindfs` 的 mtime 为 19:00:57.978353949。精确编译起止需查构建日志，mtime 只标记文件写入 |
| 19:01:18.735698 | 用户单元 `mindfs.service` 的 Started 日志，`ExecMainStartTimestamp` 与 `ActiveEnterTimestamp` 同秒 | 主进程 PID 3658800 启动，InvocationID `9bb54cada1c444e88f8f005ab060b4fb` |
| 19:48:45 / 20:07:42 | Git 提交时间及祖先关系 | `be4865b2` → `9c3501f416fe34a6da5a4636749327c559808bba` → `30638c2a907cc6bf1f30e27ffae16ef4bf402144` |
| 20:12:36.679236 | 同 PID、同会话的 `[session/model] open` | Codex，`gpt-6-luna`，`high` |
| 20:14:06.677436 | 同 PID、同会话的 `turn.send.no_response` 和 `turn.send.error` | `fail_without_recovery`，`context deadline exceeded`。距 open 89.998200 秒，外层计时起点略早于 open |
| 20:29–20:31，20:39 再查 PID 和映像 | `systemctl --user show`、`ps`、`ss`、`mindfs status` 和 `/proc/3658800/exe` | 用户单元仍为该 PID，NRestarts=0，监听 127.0.0.1:7331，系统级单元 MainPID=0。运行映像和安装文件同设备及 inode（64518:312058） |

`projectReviewSessionKey` 对动作号原文取 SHA-256 的前 16 字节。由此将现场日志关联到指定动作，排除同日其他复核超时。运行映像由 Go 1.26.5 构建，链接版本和 CLI 版本均为 `v0.5.7-6000-986-gbe4865b2`。事发版本依据同一 PID 的现场日志、连续启动记录及事发前已写入的映像交叉确认。没有事发秒级的独立二进制快照。

```text
action   pact-3b7da66dc1f3e0fe25dfacb799630099
session  project-review-3db5b21e1489abfcafc63fc767e88c88
build ID e1ef2ob6AcuSg_DGsQxy/thYjCFxVrkdSJ4IBjeiy/iY3aFJrecUYtyNbn-CSR/_FTpiJUP3RhDX0ZNpMiY
SHA-256  edaae869e62f87d108efecf5e8d6d8a3d4c2aff1c2504f8b07c87ea5d4aaacee
```

原取证命令节选。进程路径随查询时点变化，隔离复跑只需文末的测试命令。

```sh
printf %s pact-3b7da66dc1f3e0fe25dfacb799630099 | sha256sum
journalctl --user -u mindfs --since '2026-12-27 20:11:30' --until '2026-12-27 20:14:10' \
  -o short-iso-precise --grep='project-review-3db5b21e1489abfcafc63fc767e88c88'
systemctl --user show mindfs -p MainPID -p ExecMainStartTimestamp -p ActiveEnterTimestamp -p InvocationID -p NRestarts
p=$(systemctl --user show mindfs -p MainPID --value)
ps -p "$p" -o pid,lstart,etime,comm
ss -ltnp 'sport = :7331'
go version -m "/proc/$p/exe"
go tool buildid "/proc/$p/exe"
stat -Lc '%n %d:%i birth=%w mtime=%y' "/proc/$p/exe" ~/.local/bin/mindfs
sha256sum "/proc/$p/exe" /home/xiaokubao/projects/mindfs/mindfs
git merge-base be4865b2 9c3501f4
git merge-base 9c3501f4 30638c2a
git diff be4865b2 30638c2a -- server/internal/mindfs/project_delivery_review.go
```

## 哪个时钟结束了回合

1. **审批和异步边界。** `server/internal/mindfs/project_closeout_resume.go` 校验审批、授权与快照，`project_extra.go` 的 `applyProjectExtra` 复核基线后调用 `StartProjectDeliveryReview`。后者用请求 ctx 检查任务、Run、输入、Git 基线并插入 running 回执。进程内按 root 和动作号去重，数据库按原动作号去重并校验身份与基线。只有首次插入才启动 goroutine。审批由上层执行，不能把直接调用 Start 当成取得审批。
2. **总预算。** `project_delivery_review.go:runProjectDeliveryReview` 从 `context.Background()` 建立独立超时。审批请求返回后的取消不会终止已派发复核。总预算覆盖准备、模型回合和证据复查，事件不能延长。旧版 `3bcfadf6` 引入的项目路径使用 `completionVerifierIdleTimeout`（90 秒）。`9c3501f4` 改为 `completionVerifierMaxRuntime`（10 分钟）。两版 `RouterAgentRequest.Timeout` 都是 90 秒。常量见 `service_completion_verifier.go`。更早的 `696a9841` 已提供空闲看门狗，单靠它无法延长父 ctx。
3. **空闲预算。** `api/router_runtime.go:RunRouterTurn` 准备只读会话与工具后，将 `newIdleWatchdog` 的子 ctx 交给 `usecase.SendMessage`。每个传到 `OnUpdate` 的事件都调用 `Touch`。按 `agent/codex/router_rpc.go`，动态工具开始和完成、推理或正文增量对应的 RouterActivity、最终正文等可刷新空闲计时。单独的 token 用量更新只记账。看门狗按事件判断活动，文件完整性另行验证。
4. **错误传播。** `api/usecase/session_send.go` 和 `agent/codex/router_session.go` 逐层派生可取消 ctx。取消时 Codex 路径可返回 `ctx.Err()`。连续静默触发 `api/router_runtime_idle.go` 的 `errRouterTurnIdle`，`idleTurnError` 给错误加上“回合空闲超时”。父级取消或截止分别保留 `context canceled`、`context deadline exceeded`。复核捕获错误文本，用独立后台 ctx 写 failed 回执并尝试投递结果事件。服务日志在空闲翻译之前产生。
5. **证据门槛。** `project_review_reads.go` 记录成功读取的路径与字节区间，按范围逐一检查从 0 到 EOF 无缺口、大小一致且有非空白内容。越界、脱敏、残页或漏文件不能靠模型自报 pass 补齐。随后复查输入、重读比对摘要并核验工作区。`TestProjectReviewTimeoutAndCoverage` 检查父预算大于空闲预算和整提交模式下未读产物不能登记。它没有跑满旧阈值，也没有覆盖 35 文件的实际计时。

**归因。** 旧外层计时更早开始，空闲看门狗即便从未刷新也要稍后才到 90 秒。日志间隔和裸截止错误都支持外层截止。`session_recovery.go:planSendFailure` 的 no_response 只表明没有助手 MessageChunk，不能据此断言没有工具或推理事件。缺少逐次 OnUpdate、最后一次 Touch、父子 ctx cause 和提供方时间线，无法完全排除同刻上游截止，也不能认定 35 文件本身造成超时。如需细分，应由负责人核对留存的该会话事件时间戳与提供方请求日志。没有留存时，后续经批准的回合才可另采上述时间点。

## 修复范围

### 复查证据时保留真实截止原因

在模型返回后，复核执行器重读每一页并比较摘要。若此时父上下文已截止，工作区检查可能先将数据库读失败包装为 `task workspace changed`。原重读循环又把读取错误与摘要不符合并为 `review evidence changed`。这条路径发生在模型回合之后，无法解释 #296 的发送报错。现由 `projectReviewEvidenceFailure` 优先检查重读时的上下文，失败回执保留 `rechecking evidence` 和截止或取消原因。迟到的相同内容也不能通过。上下文仍有效时，读取失败或摘要不符继续阻断。

### 明确独立复核的 JSON 契约

`RunRouterTurn` 将最终文本交给 `runProjectDeliveryReview`。基线只要求“列证据”，随后由 `parseVerifierVerdict` 提取首尾花括号间文本，按 `[]string` 解码，再由项目复核对原文二次解码。对象条目触发 `cannot unmarshal object ... of type string`，单个字符串触发 `cannot unmarshal string ... of type []string`，两者都被归到“复核输出不是 JSON”。以下为按错误构造的样例，未取得近期报错的原始模型回复。

| 输入（其他字段有效且实际已读文件） | 基线行为 | 本次处理 |
|---|---|---|
| `"findings":["result.txt verified"]` 且 `"missing":[]` | 继续验据 | 继续验据 |
| `"findings":[{"path":"result.txt"}]`、对象、单个字符串或混合数组 | 解码失败 | `failed`，提示 `findings must be a string array` |
| `"findings":["ok",null]` | 空值被解为零值，仍可通过 | `failed`，定位到空项 |
| 漏写 `missing` 或写成 `null` | 按零长度处理，可通过 | `failed` |
| 同一对象先写 `"verdict":"fail"` 再写 `"verdict":"pass"` | 后值覆盖前值，可通过 | `failed`，拒绝重复字段 |

项目复核在文件、直连和非文件路径共用开发者指令和 `parseProjectReviewOutput`。只接受一个 JSON 对象，精确包含小写 `verdict`、`findings`、`missing`，后两项均为非空字符串组成的数组。仅 `pass`、证据至少一条、缺口为空时继续核验证据。合法的 `fail` 和 `uncertain` 保留证据及缺口，但回执仍为 `failed`。未知字段、额外正文和多对象均拒绝。没有约定对象式证据的字段含义，故不把对象序列化为证据或猜测字段。普通完成度复核的解析器保持原状。

## 原节点恢复时的 35 文件隔离对照

在 #297 独立工作树内用 Go overlay 临时替换两个计时常量。空闲固定为 900 ms，修复后总预算为 30 s，给未缩时的 Git 和数据库操作留出时间。旧版总预算始终等于空闲预算。旧组另将 Kanban 包差异 Go 文件映射回 `be4865b2`。两版看门狗源码相同，测试中只替换包名。使用 `newLCCloseout` 临时数据库、独立 Git 仓库、模拟审批与模拟 Codex，保留实际复核入口、基线绑定、文件工具和回执逻辑。每组 2 个交付文件加 33 个依赖，共 35 个小文件。等同的是文件数与角色，未复制 #296 内容、字节量或真实模型延迟。

模拟者在成功读页后才调用 Touch，持续进展组每页前等待 35 ms。静默组读完一页后停止活动。取消与提前截止组在 RunRouterTurn 内、看门狗父级注入可取消或限时 ctx，检验下游退出与回执分类。这里只验证回合上游取消，审批请求与后台复核的生命周期分离由源码确认。每组先断言未批准时没有复核回执，再重复恢复同一审批，终态重放同号 Start，检查模拟者仅调用一次且终态不变。

| 版本和情景 | 观测 | 回执 |
|---|---|---|
| `be4865b2` 持续读 | 读完 7 页后截止，最长间隔 142 ms，回合 907 ms | `failed`，`context deadline exceeded` |
| `30638c2a` 持续读 | 35 页，最长间隔 187 ms，回合 5.064 s | `passed` |
| `30638c2a` 重读前注入截止 | 已读 35 页，内容未变 | `failed`，误报 `review evidence changed` |
| #297 持续读 | 35 页，最长间隔 187 ms，回合 4.984 s | `passed` |
| #297 重读前注入截止 | 已读 35 页，内容未变 | `failed`，`project review: rechecking evidence: context deadline exceeded` |
| #297 真静默 | 1 页后静默 901 ms | `failed`，回合空闲超时 |
| #297 上游取消 | 第 1 页后取消 | `failed`，`context canceled` |
| #297 上游提前截止 | 注入 400 ms，回合 401 ms | `failed`，`context deadline exceeded` |
| #297 漏依赖 | 只读 34 页 | `failed`，`f34.txt` 未读完 |
| #297 缺尾页 | 35 个文件均打开，第二个交付只读 3 字节 | `failed`，`f01.txt` 未读完 |

## 35 文件复跑与结果

在 #297 工作树根目录使用 Go 1.26.5。第一条跑本次涉及的复核测试，第二条从文末附录提取独立脚本，生成临时夹具。预期失败的回执由测试断言，测试本身应该通过。

```sh
GOMAXPROCS=2 go test -count=1 -run '^(TestProjectReview.*|TestProjectDeliveryReviewAndCloseout|TestProjectDeliveryReviewRecoveryIsUnknown|TestProjectDirectCloseoutWithoutRun|TestProjectNonfileReviewCloseout)$' ./server/internal/mindfs
awk '/^<!-- begin-297 -->/{show=1;next} /^<!-- end-297 -->/{exit} show && !/^```/' docs/analysis/project-review-timeout.md | bash -e
```

本次未缩时的 Kanban 定向回归通过（60.488 s）。`TestProjectReviewOutput` 在读取实际夹具文件后检查持久回执，覆盖 21 种输出。修复前的测试已复现空条目、缺少或置空 `missing`、重复结论及额外字段误通过。修复后上述输入均失败。重读测试覆盖截止、取消、迟到的相同内容、读取失败、摘要变动与正常返回。

三组缩时对照共 10 个场景均符合预期，包含审批前拦截、重复恢复与同号重放只调用一次的断言。测试比较的是截止原因和回执，表中耗时随机器负载变化。真实单页耗时超过空闲窗口，或证据复查耗尽总预算时，仍会失败。

### 原节点已完成的回归

未缩时的仓库回归，Go 1.26.5，`-count=1`。

```sh
go test -count=1 -run '^(TestProjectReview.*|TestProjectDeliveryReviewAndCloseout|TestProjectDeliveryReviewRecoveryIsUnknown|TestProjectOwnerReplyReviewNeedsUser|TestProjectCloseoutEffectRecovery|TestLCProjectCloseout.*|TestScopedDeliveryBaseline|TestIdleWatchdog.*|TestProjectCloseoutApproval.*)$' ./server/internal/mindfs ./server/internal/api
go test -count=1 -run '^TestRouterExchange(ActivityWithoutDuplicateText|EarlyNotifications)$' ./server/internal/agent/codex
```

原节点记录三包均通过，Kanban 54.794 s、API 2.714 s、Codex 0.043 s。覆盖预算探针、完整与缺页读取、证据复用与变化、审批和回执恢复、空闲及父取消、事件转换。模拟对照在 RouterAgent 边界接入看门狗，未做真实模型端到端复核或生产重试。

## #296 恢复正式复核的条件

1. 本次修复保持 90 秒空闲与 10 分钟总预算。模拟结果不能替代正式复核。真实负载下，单次静默、总耗时、上游取消和输出不合约都可能再次阻断。
2. 正式复核前，负责人需核实实际承载项目复核的主控进程已运行含 `9c3501f4` 或等效修复的构建。要使用本次重读诊断和输出校验，还须确认构建包含 `e1c50acb` 和 `a583640c` 的改动。若仍为旧映像，须另行获得部署与生效授权。用进程映像的版本、构建标识和启动记录复核，不能只看工作树或磁盘安装文件。
3. 在原卡核对当前 Run、最新回执、任务输入、节点尝试、审批选型和工作区。确认原 2 个交付、完整 35 文件范围和基线仍有效且范围内干净。按 `project_review_scope.go`，同分支后继提交仅在祖先关系成立、范围未变、其余快照字段相同时可沿用快照。实际回执状态与快照需在原卡核实。
4. 仅负责人在 #296 原卡办理正式 Codex `gpt-6-luna` `high` 复核。若同快照的最新回执仍是本次 failed 或 unknown，按 `retry_of` 引用原动作号申请新动作并取得新审批。原号重放只核对原结果。若已有 running 则等待，若已有适用的 passed 则核验复用，若快照已变则重新绑定并审批。完整读完全部范围、证据复查通过并取得有效回执后才具备后续验收依据。


<details>
<summary>附录 · 可重跑的 35 文件对照命令</summary>

在含 #297 修改的独立工作树根目录运行。脚本仅在临时目录生成 Go overlay 和测试夹具。取本地 Git 中两个历史版本的 Kanban Go 文件，fixed 使用当前工作树。recheck 组在重读前设置已过期的截止时间，其他组不注入截止。进展组报告的 turn 从模拟者进入起算，不含返回后的证据复查。旧组只跑 progress，基线组跑 progress 和 recheck，修复组跑全部场景。预期的失败回执也必须通过断言。

<!-- begin-297 -->
```sh
D=$(mktemp -d)
cat > "$D/compare.go" <<'GO'
package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var expire297 bool

type probe297 struct {
	codexVerifierAgent
	calls atomic.Int32
	turn  func(context.Context, RouterAgentRequest) (RouterAgentResult, error)
}

func (p *probe297) RunRouterTurn(c context.Context, r RouterAgentRequest) (RouterAgentResult, error) {
	p.calls.Add(1)
	return p.turn(c, r)
}
func Test297(t *testing.T) {
	old := os.Getenv("REV") == "be4865b2"
	modes := []string{"progress"}
	if !old {
		modes = append(modes, "recheck")
	}
	if os.Getenv("REV") == "fixed" {
		modes = append(modes, "idle", "cancel", "deadline", "missing", "short")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			expire297 = mode == "recheck"
			f := newLCCloseout(t)
			ctx := t.Context()
			id := f.tasks["task-a"]
			dir := f.store.root.RootPath
			names := []string{"result.txt"}
			for i := 1; i < 35; i++ {
				n := fmt.Sprintf("f%02d.txt", i)
				names = append(names, n)
				must(t, os.WriteFile(filepath.Join(dir, n), []byte("evidence"), 0600), "write")
			}
			for _, a := range [][]string{{"init"}, append([]string{"add"}, names...), {"-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "fixture"}} {
				must(t, exec.Command("git", append([]string{"-C", dir}, a...)...).Run(), "git")
			}
			sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
			f.svc.ProjectReviewAllowed = func(s RouterSelection) bool { return s == sel }
			ask := f.request(t, "review", map[string]any{"reviewer": sel, "delivery_files": names[:2], "dependency_files": names[2:]}, true)
			status := func() ProjectDeliveryReview {
				v, e := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, e, "status")
				return v
			}
			if status().Status != "not_requested" {
				t.Fatal("early review")
			}
			p := &probe297{}
			p.turn = func(parent context.Context, r RouterAgentRequest) (RouterAgentResult, error) {
				start := time.Now()
				d, _ := parent.Deadline()
				budget := d.Sub(start)
				if r.Timeout != 900*time.Millisecond || (budget <= r.Timeout) != old || !r.ReadOnly {
					t.Error("budget/readonly", budget, r.Timeout)
				}
				c, stop := context.WithCancel(parent)
				defer stop()
				if mode == "deadline" {
					var end context.CancelFunc
					c, end = context.WithTimeout(c, 400*time.Millisecond)
					defer end()
				}
				w := newIdleWatchdog(c, r.Timeout)
				defer w.Close()
				child := w.CtxOr(c)
				pages := 0
				last := start
				gap := time.Duration(0)
				defer func() {
					t.Logf("outer=%v turn=%v pages=%d maxGap=%v sinceLast=%v cause=%v", budget, time.Since(start), pages, gap, time.Since(last), context.Cause(child))
				}()
				for i, n := range names {
					if mode == "missing" && i == 34 {
						break
					}
					if i == 1 && (mode == "idle" || mode == "cancel" || mode == "deadline") {
						if mode == "cancel" {
							stop()
						}
						<-child.Done()
						if w.TimedOut() != (mode == "idle") || mode == "cancel" && time.Since(last) > 100*time.Millisecond || mode == "idle" && time.Since(last) < r.Timeout {
							t.Error("wrong termination")
						}
						return RouterAgentResult{}, idleTurnError(w, r.Timeout, child.Err())
					}
					if mode == "progress" {
						select {
						case <-child.Done():
							return RouterAgentResult{}, idleTurnError(w, r.Timeout, child.Err())
						case <-time.After(35 * time.Millisecond):
						}
					}
					limit := 32
					if mode == "short" && i == 1 {
						limit = 3
					}
					raw, _ := json.Marshal(map[string]any{"path": n, "max_bytes": limit})
					out, e := r.Tools[0].Handler(child, raw)
					if child.Err() != nil {
						return RouterAgentResult{}, idleTurnError(w, r.Timeout, child.Err())
					}
					var page struct {
						Content   string
						Truncated bool
					}
					if e != nil || json.Unmarshal([]byte(out), &page) != nil || page.Content == "" || page.Truncated != (limit == 3) {
						return RouterAgentResult{}, fmt.Errorf("read %s: %v %s", n, e, out)
					}
					pages++
					gap = max(gap, time.Since(last))
					last = time.Now()
					w.Touch()
				}
				return RouterAgentResult{SessionKey: r.SessionKey, FinalText: `{"verdict":"pass","findings":["checked result.txt"],"missing":[]}`}, nil
			}
			f.svc.SetRouterAgent(p)
			f.approve(t, ask)
			until := time.Now().Add(40 * time.Second)
			v := status()
			for v.Status == "running" && time.Now().Before(until) {
				time.Sleep(10 * time.Millisecond)
				v = status()
			}
			t.Logf("status=%s error=%q", v.Status, v.Error)
			want := map[string]string{"idle": "回合空闲超时", "cancel": "context canceled", "deadline": "context deadline exceeded", "missing": "f34.txt", "short": "f01.txt"}[mode]
			if old || expire297 {
				want = "context deadline exceeded"
			}
			if expire297 && os.Getenv("REV") == "30638c2a" {
				want = "review evidence changed"
			}
			if len(projectScopeFiles(v.Baseline)) != 35 || (want == "" && v.Status != "passed") || (want != "" && (v.Status != "failed" || !strings.Contains(v.Error, want))) {
				t.Fatal("unexpected receipt")
			}
			must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, v.ActionID, sel, v.Baseline), "replay")
			if p.calls.Load() != 1 || status().Status != v.Status {
				t.Error("replayed")
			}
		})
	}
}
GO
cat > "$D/compare.py" <<'PY'
import json, os, pathlib, subprocess, sys
D = pathlib.Path(__file__).resolve().parent
K = pathlib.Path("server/internal/mindfs").resolve()
def git(*args):
    return subprocess.check_output(["git", *args], text=True)
def overlay(rev):
    tmp = D/rev
    tmp.mkdir(exist_ok=True)
    files = {}
    def add(name, text):
        (tmp/name).write_text(text)
        files[str(K/name)] = str(tmp/name)
    if rev != "fixed":
        for line in git("diff", "--name-status", rev, "--", "server/internal/mindfs/*.go").splitlines():
            op, path = line.split("\t")
            if op == "A":
                files[str(pathlib.Path(path).resolve())] = ""
            else:
                add(pathlib.Path(path).name, git("show", rev+":"+path))
    add("zz297_idle_test.go", (K.parent/"api/router_runtime_idle.go").read_text().replace("package api", "package kanban"))
    add("zz297_probe_test.go", (D/"compare.go").read_text())
    name = "service_completion_verifier.go"
    add(name, (K/name).read_text().replace("90 * time.Second", "900 * time.Millisecond").replace("10 * time.Minute", "30 * time.Second"))
    name = "project_delivery_review.go"
    src = pathlib.Path(files.get(str(K/name), K/name)).read_text()
    marker = "for _, v := range checked {"
    assert src.count(marker) == 1
    add(name, src.replace(marker, """if expire297 {
        var end context.CancelFunc
        ctx, end = context.WithDeadline(ctx, time.Unix(1,0))
        defer end()
    }
    """ + marker))
    path = tmp/"overlay.json"
    path.write_text(json.dumps({"Replace": files}))
    return str(path)
for rev in sys.argv[1:]:
    print(rev, flush=True)
    subprocess.run(["go", "test", "-overlay", overlay(rev), "-count=1", "-run", "^Test297$", "-v", "./server/internal/mindfs"],
                   env=dict(os.environ, REV=rev, GOMAXPROCS="2"), check=True)
PY
python3 "$D/compare.py" be4865b2 30638c2a fixed
```
<!-- end-297 -->

</details>
