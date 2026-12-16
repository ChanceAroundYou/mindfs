# 文档审计修复复核记录（2026-12-04）

> 对象：本轮「入口与计划文档 7 项 + 规则目录 10 项」文档审计修复（共 17 项），加第一轮记录 §4 的 3 条遗留 —— 合计 **20 条**。
> 第一轮复核基线：HEAD `6086ba72`（`docs: 移出计划索引中已进入发布 tag 的四条记录`），工作区干净（`git status --porcelain` 空），时间 2026-12-04 08:04–08:16 +0800。
> 第二轮（修复 + 复核）基线：HEAD `be18d731`（`docs: 修正文档审计复核发现的五处口径`），时间 2026-12-04 08:4x–08:5x +0800，见 §7。
> 方式：每条主张给出 **文件:行 + 现状摘录 + 承载提交**，门禁类主张给出 **命令 + 退出码 + 关键输出行**。
> 两轮都只做只读核对与本地提交：未改代码、未部署、未重启任何服务、未 push。

## 1. 结果统计

第一轮（HEAD `6086ba72`，§2）：

| 判定 | 数量 | 条目 |
|---|---|---|
| PASS | 15 | 1–14、16 |
| PARTIAL | 1 | 17（点名的 `pool.go` / `proxy.go` 一致，同块的「2026-12-04 快照」声明不成立） |
| FAIL | 1 | 15（`SQLite 回滚` 措辞仍在，且与同文件另一行互相矛盾） |

第二轮修复后（HEAD `be18d731`，§7）：

| 判定 | 数量 | 条目 |
|---|---|---|
| PASS | **20** | 1–17 全部，加原 §4 的 3 条遗留（roles.md 措辞 / wsl 列语义 / PLAN_HISTORY 判据指路） |
| PARTIAL | 0 | — |
| FAIL | 0 | — |

第二轮复跑的 6 组门禁与自洽检查全部退出码 0（§7.2）；第二轮新查出 1 条**不在 20 条范围内**的存量问题（TODO.md 第二个软线块 65/120 处行数过期，该块自带 2026-11-22 标签），列在 §4-6，未动。

## 2. 逐项核对（A）

承载提交用 `git log -1 --format='%h %s' -S'<新增串>' -- <文件>` 定位；`git show --numstat <c>` 附文件规模。

### 2.1 入口与计划文档

**1 — wsl 节点名 `pc-wsl`，不与 pc 同名：PASS**

- `AGENTS.md:22`：`| **wsl** | WSL Ubuntu 24.04 | `pc.xiaokubao.space` / `nnb` | **`pc-wsl`** | … `127.0.0.1:7331` |`
- `docs/node-roles.md:23`（列名是「主机名 / 节点名」）：`| **wsl** | WSL Ubuntu 24.04 | `pc.xiaokubao.space` / **`pc-wsl`** | `worker` |`
- 对照 `scripts/deploy-wsl.sh:33`：`if ! bash "$ROOT/scripts/relay-enroll.sh" --node pc-wsl --host "$WSL_HOST" --no-wait; then`
- 承载提交：`7c2d0637 docs: 修复入口与计划文档的七项审计发现`（该提交把 wsl 行改为 `pc-wsl`）。
- 线上反证检查（只读 GET）：`curl -s http://127.0.0.1:7331/mindfs/api/nodes` → 四条节点名依次为 `home` / `pc-wsl` / `fn` / `pc`，无两个 `pc`。命令：

  ```bash
  curl -s http://127.0.0.1:7331/mindfs/api/nodes | python3 -c "import sys,json;print([(r['name'],r['role']) for r in json.load(sys.stdin)])"
  # [('home','controller'), ('pc-wsl','worker'), ('fn','worker'), ('pc','edge')]
  ```

- 遗留（不影响判定，见 §4-4）：两表的该列填法不同 —— 根 `AGENTS.md` 填 ssh 用户 `nnb`，`docs/node-roles.md` 填节点名 `pc-wsl`。

**2 — pc 重启列与 `deploy-pcwin.sh` 实际序列一致：PASS**

- `AGENTS.md:24` 重启列：``schtasks /end` → 停 Session 1 同名 `mindfs.exe` → `schtasks /run`；见 `scripts/deploy-pcwin.sh`
- `docs/node-roles.md:25` 同口径并写「完整序列见 `scripts/deploy-pcwin.sh`」。
- 脚本实证：`scripts/deploy-pcwin.sh:42` `ssh … 'schtasks /end /tn mindfs'`；`:43` 注释「`schtasks /end` 只结束 S4U 计划任务启动的 Session 0 实例。Session 1 托盘启动的同名…」；`:58` 用 PowerShell（UTF-16LE EncodedCommand）强杀 Session 1 占用者；`:97` `ssh … 'schtasks /run /tn mindfs'`。
- 单元列「计划任务 `\mindfs`（S4U + Boot/Logon，Session 0）」实证（只读）：

  ```bash
  ssh pc "schtasks /query /tn mindfs /xml"   # 退出码 0
  # <LogonType>S4U</LogonType>
  # <Triggers><BootTrigger /><LogonTrigger /></Triggers>
  # <Command>C:\Users\10178\AppData\Local\Programs\MindFS\bin\mindfs.exe</Command>
  ```

- 承载提交：`7c2d0637`（重启列补全）、`6bfe0280 docs: 对齐入口文档的节点事实与默认访问路径`（触发器措辞 `BootTrigger` → `Boot/Logon 触发`）。

**3 — DEPLOY_HISTORY 权威块降级 + 2026-12-04 只读复核 + v0.5.5-1500→v0.5.7-2000 补记：PASS**

- `docs/plans/DEPLOY_HISTORY.md:3`：「本文件是历史记录，当前状态看下方「2026-12-04 只读复核」」
- `:5` `## 当前部署状态（2026-12-04 只读复核）`；`:7`「本轮只做只读核对，未部署、未重启、未 push」；`:11-14` 四端版本串与角色表；`:16` 本机 `current_version` 判据；`:18`「复核时仓库 HEAD 为 `v0.5.7-2000-43-gca2c2f8a`；四端运行 `v0.5.7-2000-25-g8419bb6c`，比 HEAD 少 18 个提交」。
- `:20` `### v0.5.5-1500 → v0.5.7-2000 发布 / 部署记录`；`:24` `v0.5.5-1500`、`:25` `v0.5.5-1600`、`:30` `v0.5.7-2000`；`:32` 明示「没有逐次记录 v0.5.5-1500 之后的每次四端核对」。
- `:34` `## 历史快照：2026-11-24 部署状态（原文，不再代表当前状态）`；`:36`「原「部署状态（权威…）」块降级为历史快照」。
- 承载提交：`7c2d0637`（该文件 +37/-… 行）。
- 现场复核（只读 GET，退出码 0）——四端版本与角色与 `:11-14` 逐字一致：

  ```bash
  ~/.local/bin/mindfs --version
  # mindfs version: v0.5.7-2000-25-g8419bb6c
  curl -s http://127.0.0.1:7331/mindfs/api/app/update | head -c 120
  # {"current_version":"v0.5.7-2000-25-g8419bb6c", …}
  for u in https://pc.xiaokubao.space/mindfs/health https://fn.xiaokubao.space/mindfs/health https://pc.xiaokubao.space/mindfs-win/health; do curl -s --max-time 8 "$u"; echo; done
  # {"instanceId":"721372d9-…","role":"worker","version":"v0.5.7-2000-25-g8419bb6c"}
  # {"instanceId":"97006e75-…","role":"worker","version":"v0.5.7-2000-25-g8419bb6c"}
  # {"instanceId":"pc","role":"edge","version":"v0.5.7-2000-25-g8419bb6c"}
  ```

  本机侧按 `AGENTS.md` 的判据同时核对了 `--version` 与 `/mindfs/api/app/update` 的 `current_version` 相同（不只比磁盘文件）。

**4 — 计划索引口径与计划正文/验收文档一致：PASS（条目已不在 README）**

- 现状：`docs/plans/README.md` 已无该条目（`grep -n "session-view-loading" docs/plans/README.md` 无命中，`6086ba72` 移出）；条目现居 `docs/plans/PLAN_HISTORY.md:179`：

  > 代码已合入 `v0.5.7`；本地门禁与隔离验收记录见验收文档 §4，A–F 线上/隔离验收未执行（需单独授权）。

- 计划正文 `docs/plans/2026-11-29-session-view-loading-repair.md:3`：

  > 状态：代码已合入 main 并随 `v0.5.7` 发布；本地门禁与隔离验收记录见验收文档 §4，A–F 线上/隔离验收未执行。…Active 状态以 `docs/plans/README.md` 为准。

- 验收文档 `docs/plans/2026-11-29-session-view-loading-repair-acceptance.md:3`：

  > 状态：代码已合入 main 并随 `v0.5.7` 发布；**本地门禁已执行**（结果见 §4，2026-11-29）；A–F 线上/隔离运行验收未执行。

- 验收文档 §4 确实存在：`grep -n "^## 4" → 89:## 4. 结果记录`（§1 基线事实 / §2 门禁矩阵 / §3 A–F 运行验收 / §5 上线边界）。
- 承载提交：`7c2d0637`（三处状态行同时改写）、`6086ba72`（条目从 Active 移入历史）。
- 判据说明：审计项原文写「`docs/plans/README.md` 里的状态口径」；在 HEAD 上该条目已按「实现提交已进入发布 tag」判据移出索引，口径一致性核对改在条目现居处（PLAN_HISTORY）执行，三处一致。

**5 — 已交付计划移出 Active，Active 只留仍有剩余动作的条目：PASS**

- `docs/plans/README.md:10` `## Active` 下现存 5 条（行 15/17/19/21/23），逐条核对其剩余动作：
  - `:15` router-opening-say（G-VL）——「未 push、未部署、未重启」
  - `:17` shell-cache-invalidation（G-VK）——「未 push、未部署、未重启」
  - `:19` mobile-ui-polish（G-UZ）——「未 push、未部署、未重启」
  - `:21` hasee 五项（G-QV / G-QW）——「P0/P1 完成，P2–P4 未动工」
  - `:23` agent-settings-unified —— 计划正文 `docs/plans/agent-settings-unified.md:5`「状态：**Active**（实现中）」
- 移入处：`docs/plans/PLAN_HISTORY.md:145` `### 2026-12-04 从索引 Active 移入的条目（索引原文保留）`（在 `:97` `## Completed or superseded history` 之下）、`:165` `## 2026-12-04 从 Active 索引移出的执行记录`；`:168` 给出移出原因「实现提交已进入发布 tag `v0.5.7-2000` … 或计划自身已标记为完成/提案」；`:90` 归档判据「一条计划移入下方历史表的条件是它的**实现提交已落在已发布的 tag 里**」。
- 判据可机器核对（HEAD 之后共 53 个提交在 tag 之外，tag = `90a37e46`）：

  ```bash
  git tag --sort=-creatordate | head -3          # v0.5.7-2000 / v0.5.7-1000 / v0.5.7
  git merge-base --is-ancestor f81f4422 v0.5.7-2000 && echo in   # in（948c700d 同）
  git rev-list --count v0.5.7-2000..HEAD         # 53
  ```

  `f81f4422 / 948c700d` 是 `6086ba72` 移出的「边缘端节点表」条目在 `PLAN_HISTORY.md:161` 点名的实现提交，确在 tag 内 → 该次移出符合判据。
- 广度核对：对 `:165` 小节全部条目抽 Scope 组号并测 tag 祖先 —— 73 组中 69 组用严格 `--grep='Scope: G-XX'` 即在 tag 内；4 组（G-RG / G-QH / G-QK / G-MZ）严格 grep 取不到提交，改用 `--grep=<组号>` 后都有提交（组号写在正文而非 `Scope:` 前缀）；10 条早于 Scope 机制的条目无组号，机器不可核对，只能按「已标记完成/提案」认定。
- 承载提交：`7c2d0637`（首次移出）、`f11dceaf docs: 计划索引只保留 Active，已完成条目移入历史`、`6086ba72`。
- 判据说明：移入的是 `## Completed or superseded history` 下的原文条目小节，不是 `:99` 那张「计划 / 原记录状态 / 当前口径」表格的新行。

**6 — PLAN_HISTORY 不再有第二份 `## Active` 清单，原文未丢：PASS**

- HEAD 无 `^## Active$`（`grep -n "^## Active" docs/plans/PLAN_HISTORY.md` 只命中 `:5` `## Active 条目执行记录（非状态来源）`）。
- `:3`「本文件是历史记录，不维护 Active 清单；Active 只以 [plans 索引](../../plans/README.md) 为准」；`:7`「本节原文保留，但不是 Active 清单」。
- 改名链：`7c2d0637` 把 `## Active` 改为 `## 历史快照：原 Active 条目执行记录（2026-12-04 冻结）`（`git show 7c2d0637 -- docs/plans/PLAN_HISTORY.md`：`-## Active` / `+## 历史快照：…`）；`f11dceaf` 再改为现名。
- 原文未丢的机器核对：取 `7c2d0637^` 的 PLAN_HISTORY 全部条目行（53 条），逐条查其前 120 字符是否存在于 HEAD 的 PLAN_HISTORY 或 README：52 条逐字存在；5 条（`2026-11-19-answer-waiting-node` / `2026-11-19-task-gate-and-reports-unfold` / `2026-11-14-task-router-super-agent` / `image-zoom-and-file-auto-refresh` / `de-brand-and-ios-shell`）链接行保留在 `:152-156`，长描述改写入 Completed 表的「当前口径」列（`:106-110`）。用长句片段核对，五句在 HEAD 均仍在：

  ```bash
  # 对「仍然存在的产品缺口」「任务 #88「收尾」面板四条问题」「P0 已实现并完成隔离验收（shadow）」
  # 「同批收编在飞的 G-KJ APK 自更新」「保留 `upstream` 血缘与定制清单」逐句比对 7c2d0637^ 与 HEAD：OLD-HIT / HEAD-HIT ×5
  ```

  README 侧 73 条条目 0 丢失。
- 判据说明：这 5 条的正文从条目行改写成表格行，文字未删但排版变了；审计项要求「原文未丢」按「文字仍在、可定位」成立。

**7 — pc-win 的 `role=worker` 标注为当时口径，与现报 `role=edge` 不冲突：PASS**

- `docs/plans/DEPLOY_HISTORY.md:36`「其中的「未部署 / 待重启 / `role=worker`」只适用于 2026-11-24 当次。pc 的 `/health` 现报 `role=edge`」
- `:47`「`bin/mindfs.exe` PID 31216 LISTENING、health 200 `role=worker`（2026-11-24 当时口径；现报 `role=edge`，见「三角色口径」与本文顶部复核）」
- 现口径锚点：`docs/node-roles.md:13`（`edge` 行的本机实例 = pc）、`:25`（pc 角色列 `edge`）、`docs/plans/DEPLOY_HISTORY.md:14`（pc = `edge`）。
- 现场反证（只读 GET）：`curl -s https://pc.xiaokubao.space/mindfs-win/health` → `"role":"edge"`。
- 承载提交：`7c2d0637`。

### 2.2 规则目录

**8 — 示例不再用 `G-X` 占位符（应为 `G-XX`）：PASS**

- `AGENTS.md:85`：「3. **提交信息标 `Scope: G-XX`**，与清单组号对应。」（承载 `6bfe0280`）
- `docs/agent/rules/common/commit-and-customization.md:28`：「讲机制的文档里写示例一律用 `G-XX`（同字母重复算模板占位，扫描器跳过）」（承载 `f58bbd0b`，该提交同时删掉旧 `Scope: G-X`` 示例）
- 全库核对：`grep -rn "G-X" AGENTS.md docs/agent/rules/ | grep -v "G-XX"` → 无输出（grep 退出码 1）。

**9 — roles.md 与 directory.md 判据口径统一，且与代码一致：PASS**

- `docs/agent/rules/backend/roles.md:25`：「`ControlPlanePrefixes()` 供枚举，`IsControlPlane(path)` 作判定；两者都按路径**段**匹配…」
- `docs/agent/rules/backend/directory.md:26`：「`nodeinfo.ControlPlanePrefixes()` 供枚举，`nodeinfo.IsControlPlane(path)` 作判定；新增端点必须先定面…`role_test.go` 钉住「数据面端点不在表内」」
- 代码锚点：`server/internal/nodeinfo/role.go:156` `func ControlPlanePrefixes() []string`（返回表副本）、`:166` `func IsControlPlane(path string) bool`（`path == prefix || strings.HasPrefix(path, prefix+"/")` = 段边界匹配）。`server/internal/nodeinfo/role_test.go` 存在。
- 承载提交：`f58bbd0b`（roles.md）、`ba279ac6 docs: 修正规则文档的失效符号与前端数据库重复约束`（directory.md 补 `nodeinfo.` 包名）。
- 遗留（§4-3）：`roles.md:25` 的「两者都按路径段匹配」只对 `IsControlPlane` 成立，`ControlPlanePrefixes()` 只做枚举。

**10 — TODO 超线清单指向 2026-12-03 棘轮基线，旧 2026-11-22 列表标为历史：PASS**

- `docs/agent/rules/backend/TODO.md:12-13`：「2026-11-22 复核见下方小节（历史记录）；当前超线清单以 2026-12-03 的 [file-size-baseline.txt](../../agent/rules/backend/file-size-baseline.txt) 为准，全仓已无 >500 行 Go 文件」
- `:8` 小节标题「超硬线（>500）—— 2026-10-16 首轮清零（历史记录）」；`:30` `### 2026-11-22 复核：硬线再次被突破`；`:45`「**以下 16 项是 2026-11-22 的历史快照，已被 2026-12-03 基线取代，不要按它排期**」；`:64` `### 2026-12-03 复核：改为棘轮基线（当前口径）`；`:77`「现为 **0 个，基线清零**」；`:79-80` 指明棘轮执行者 `TestAllGoFilesStayBelowTheHardLine`。
- 机器核对（`file-size-baseline.txt` 只有 4 行注释、0 条记录 ⇒ 全部手写 Go 必须 ≤500）：

  ```bash
  wc -l docs/agent/rules/backend/file-size-baseline.txt   # 4（无基线条目）
  # 遍历 server/ cli/ 全部 .go 行数 >500 的文件：0 个
  ```

- 承载提交：`f58bbd0b`。

**11 — 不再引用不存在的 `scheduled` 包 `GetSessionManager`：PASS**

- `docs/agent/rules/backend/data-ownership.md:10`：「（调用点：`AppContext.GetSessionManager(rootID)`，`server/internal/api/appcontext_services.go`）」
- 代码锚点：`server/internal/api/appcontext_services.go:23` `func (s *AppContext) GetSessionManager(rootID string) (*session.Manager, error)`。
- 全库核对：`grep -rn "GetSessionManager" docs/agent/rules/` 只命中上面那一行，且带的是 api 路径；规则文档内无 `scheduled` 包 + `GetSessionManager` 的组合。
- 承载提交：`f58bbd0b`。

**12 — 前端行数自查覆盖 `web/src` + `web/tests` 的 `.ts/.tsx/.mjs/.css`：PASS**

- `docs/agent/rules/frontend/reviewer-checklist.md:24`：

  ```bash
  find web/src web/tests \( -name "*.ts" -o -name "*.tsx" -o -name "*.mjs" -o -name "*.css" \) -print0 | xargs -0 wc -l | awk '$1>500'
  ```

- 实际执行该口径（在 `web/` 目录、路径前缀相应调整为 `src` / `tests`）：无单文件 >500 行（只有 `wc` 的 total 行）；机器复核 `web/src` + `web/tests` 四类文件 >500 行者 **0 个**。
- 承载提交：`f58bbd0b`（旧命令只扫 `web/src` 的 `.ts/.tsx`）。

**13 — naming.md 允许页面/壳层 `.css` 与 `xxxStyles.ts` 并存并指向 CSS 基线规则：PASS**

- `docs/agent/rules/frontend/naming.md:11`：「CSS 文件 | 全局样式用 `.css`；页面/壳层组件可用组件级 `.css`，纳入 500 行棘轮（见 [file-size.md](../../agent/rules/frontend/file-size.md)）；其余组件样式内联或 `xxxStyles.ts` | `index.css`、`SettingsPage.css`」
- 指向的规则确有 CSS 口径：`docs/agent/rules/frontend/file-size.md:6`（适用范围含 `.css`）、`:15-16`「2026-12-03 补：CSS 之前不在门禁内，`index.css`（1,575）与 `SettingsPage.css`（521）长期免检。现由同一测试按 `web/tests/css-size-baseline.txt` 走棘轮」。
- 引用可解析：`docs/agent/rules/frontend/file-size.md` 存在（26 行）；`web/tests/css-size-baseline.txt` 存在（4 行注释、0 条记录）；执行者是 `web/tests/reviewer-architecture-rules.test.mjs:43-44`（读 `web/tests/css-size-baseline.txt`）。
- 现场核对：`web/src/index.css`、`web/src/components/settings/SettingsPage.css` 存在且均 ≤500 行（§2-12 的遍历）。
- 承载提交：`f58bbd0b`。

**14 — 后端 Reviewer 覆盖映射指向 `ws_dispatch_test.go`：PASS**

- `docs/agent/rules/backend/reviewer-checklist.md:27`：「WS handler 异步派发：`server/internal/api/ws_dispatch_test.go`（`TestWSRequestHandlersAreDispatchedAsynchronously`）」
- 代码锚点：`server/internal/api/ws_dispatch_test.go:73` `func TestWSRequestHandlersAreDispatchedAsynchronously(t *testing.T)`（文件 127 行）。
- 实际运行（命令 + 退出码 0）：

  ```bash
  go test -count=1 -v -run TestWSRequestHandlersAreDispatchedAsynchronously ./server/internal/api/
  # === RUN   TestWSRequestHandlersAreDispatchedAsynchronously
  # --- PASS: TestWSRequestHandlersAreDispatchedAsynchronously (0.00s)
  # ok  	mindfs/server/internal/api	0.009s
  ```

- 承载提交：`f58bbd0b`。

**15 — 前端 Reviewer 清单不再残留后端术语：FAIL**

- 已到位：`handler` / `usecase` 字样在 `docs/agent/rules/frontend/reviewer-checklist.md` 全部消失（`grep -n "handler\|usecase" docs/agent/rules/frontend/reviewer-checklist.md` 无命中）。
- 未到位（`grep -n "SQLite\|回滚" docs/agent/rules/frontend/reviewer-checklist.md`）：
  - `:14`「新组件/hook/service 同批提供 Vitest 行为测试；**SQLite 变更与回滚说明**由后端 Reviewer 清单负责。」—— 作为「移交给后端」的说明，本身可接受；
  - `:32`「复用检查、跨组件状态归属、用户可见行为和**数据库回滚说明**：reviewer 按本表检查并在变更说明中给出依据。」—— 这一行仍把「数据库回滚说明」列为本表要检查的项目，与 `:14` 的「由后端 Reviewer 清单负责」互相矛盾，属于残留。
- 承载提交：`f58bbd0b`（该提交删了检查项本体，但自动覆盖映射的末行没同步）。

**16 — frontend/database.md 与 backend/data-ownership.md 不再逐字重复，交叉引用可解析：PASS**

- `docs/agent/rules/frontend/database.md:3-5`：「数据归属、Schema 只增不改、惰性迁移与后端库文件回滚要求以 [backend/data-ownership.md](../../agent/rules/backend/data-ownership.md) 为唯一正文；本文件不再重复。」前端只留两条契约（状态合并 / 退役列）。
- `docs/agent/rules/backend/data-ownership.md:6`：「前端 [database.md](../../agent/rules/frontend/database.md) 只保留状态合并与退役列契约，本节是唯一正文。」
- 逐字重复核对：两文件非空行交集 **0**（长度 >8 的公共行 0 条）；按句号/分号切句后长度 >12 的公共句子 **0** 条。
- 交叉引用可解析：链接检查覆盖 `AGENTS.md`、`docs/node-roles.md`、`docs/plans/*.md`、`docs/agent/rules/**/*.md` 共 86 个文件、219 条相对链接，**0 条断链**（脚本见 §3-6）。
- 承载提交：`ba279ac6`。

**17 — TODO 软线行数快照与实际行数一致（至少 pool.go / proxy.go）：PARTIAL**

- 点名的两项一致：

  ```bash
  wc -l server/internal/agent/pool.go server/internal/agent/proxy/proxy.go
  # 286 server/internal/agent/pool.go      ← TODO.md:102「`pool.go`（286 行，已达标）」
  # 478 server/internal/agent/proxy/proxy.go ← TODO.md:106「`proxy.go`（478）」
  ```

  `proxy.go` 由 `f58bbd0b` 从 461 刷新为 478。
- 同块其余不一致（该块 `:85` `## 软线区间（300–500）—— 下次动它时顺手拆`、`:87`「行数为 2026-12-04 快照；改动文件时同步更新数字」）。对该块 85–135 行的 22 个带数字条目做机械比对，6 条与实际行数不符：

  | TODO.md 行 | 文件 | 文档值 | 实际（`wc -l`） |
  |---|---|---|---|
  | 93 | `server/app/server.go` | 171（已达标） | 377 |
  | 94 | `server/app/workspace.go` | 290（已达标） | 460 |
  | 110 | `server/internal/api/usecase/session_fork.go` | 170（已达标） | 166 |
  | 111 | `server/internal/api/usecase/session_subagents.go` | 235（已达标） | 299 |
  | 112 | `server/internal/api/usecase/session_turn_identity.go` | 172（已达标） | 182 |
  | 122 | `server/internal/update/release_fetch.go` | 253（已达标） | 274 |

  核对命令（同 §3-7 的脚本口径，限定该块）。其中只有 `server.go`（377）与 `workspace.go`（460）越过 300 软线却仍标「已达标」，与该文件「超过软线就判断职责边界并记录拆分安排」的口径冲突；`session_subagents.go` 299、`release_fetch.go` 274 仍在软线内。
  > 更正：本记录第一版此处写作「93 / 94 / 111 / 122 已越过 300 软线」，实测只有前两处 >300（299 与 274 未过线）。按实测更正，不改判定结论。
- 结论：审计项点名的范围成立，块级「2026-12-04 快照」声明不成立，故记 PARTIAL 并进 §4。已由 §7-2 修掉并复核。

## 3. 门禁与自洽复跑（B）

全部只读；未运行写操作型脚本（`scripts/mutate.sh` 未跑），未 build、未 install、未重启、未 push。

| # | 命令 | 退出码 | 关键输出 |
|---|---|---|---|
| 1 | `make check-upstream` | 0 | `✓ 全部通过：3240 个 delta 文件被 514 组完整覆盖`（baseline = `9ab95722` upstream/main） |
| 2 | `cd web && npx vitest run tests/agent-docs.test.mjs tests/agent-docs-contract.test.mjs` | 0 | `✓ tests/agent-docs.test.mjs (3 tests)`、`✓ tests/agent-docs-contract.test.mjs (3 tests)`、`Test Files 2 passed (2)` / `Tests 6 passed (6)`（vitest v2.1.9，root `web/`） |
| 3 | `go run ./scripts/scope-id check` | 0 | `✓ 全部通过：514 个组号唯一，计划引用全部已登记` |
| 4 | `cd web && npx tsc --noEmit` | 0 | 日志 1 行，仅 npm 的 `allow-scripts` 警告，无 TS 报错 |
| 5a | `go test -count=1 -run Maintenance ./server/internal/sessionmaintenance/... ./server/internal/api/... ./server/internal/kanban/... ./server/app/... ./cli/cmd/...` | 0 | `ok` 六个包；`-v` 复核计数 `PASS=12 FAIL=0` |
| 5b | `cd web && npx vitest run tests/session-maintenance.test.mjs tests/session-maintenance-timeout.test.mjs` | 0 | `✓ tests/session-maintenance.test.mjs (15 tests)`、`✓ tests/session-maintenance-timeout.test.mjs (2 tests)`、`Tests 17 passed (17)` |
| 6 | 相对链接检查（§3-6 脚本） | 0 | `markdown files checked: 86; relative links checked: 219; broken: 0` |
| 7 | 行数/快照机械核对（§3-7 脚本） | 0 | `Go files >500: 0`、`web files >500: 0`；TODO 软线块 `checked=22 mismatch=6` |
| 8 | `cd web && npx vitest run tests/naming-convention.test.mjs tests/reviewer-architecture-rules.test.mjs` | 0 | `Tests 11 passed (11)` —— 前端 Reviewer 清单 `:29-30` 声称的自动覆盖映射确有对应测试 |

补充说明（诚实记录一次作废的跑法）：5b 第一次误在仓库根执行，vitest 以 v5.1.2 从根目录跑了 7 个文件 65 条测试。那不是项目的前端门禁（前端门禁的 vitest 是 `web/` 里的 v2.1.9、root 为 `web/`），该次结果作废，上表用的是 §5b 在 `web/` 内的重跑。

### 提交后复核

上表的门禁是在提交本记录**之前**取的。本记录提交（提交前 HEAD = `6086ba72`，只含 `docs/plans/2026-12-04-docs-audit-verification.md` 与 `docs/upstream-customizations.yaml` 两个 pathspec）之后重跑：

```bash
git status --porcelain            # 空
make check-upstream               # 退出码 0
# ✓ 全部通过：3241 个 delta 文件被 514 组完整覆盖    ← 由 3240 变 3241，即本记录自身被 G-BM 覆盖
go run ./scripts/scope-id check   # 退出码 0：514 个组号唯一，计划引用全部已登记
```

### §3-6 链接检查脚本

```bash
python3 - <<'PY'
import re,os,glob
files=['AGENTS.md','docs/node-roles.md']+glob.glob('docs/plans/*.md')+glob.glob('docs/agent/rules/**/*.md',recursive=True)
link=re.compile(r'\[([^\]]*)\]\(([^)]+)\)')
bad=[];total=0
for f in files:
    for i,l in enumerate(open(f).read().splitlines(),1):
        for m in link.finditer(l):
            t=m.group(2).strip()
            if t.startswith(('http://','https://','mailto:','#')): continue
            total+=1
            p=t.split('#')[0]
            if p and not os.path.exists(os.path.normpath(os.path.join(os.path.dirname(f),p))): bad.append((f,i,t))
print(f"markdown files checked: {len(files)}; relative links checked: {total}; broken: {len(bad)}")
for b in bad: print("BROKEN",b[0]+":"+str(b[1]),"->",b[2])
PY
```

### §3-7 行数机械核对脚本

```bash
python3 - <<'PY'
import os
def over(root,exts,limit=500):
    out=[]
    for dp,dn,fn in os.walk(root):
        dn[:]=[d for d in dn if not d.startswith('.')]
        for f in fn:
            if f.endswith(exts):
                p=os.path.join(dp,f); n=sum(1 for _ in open(p,'rb'))
                if n>limit: out.append((n,p))
    return sorted(out,reverse=True)
print("Go files >500:",len(over('server',('.go',))+over('cli',('.go',))))
print("web files >500:",len(over('web/src',('.ts','.tsx','.mjs','.css'))+over('web/tests',('.ts','.tsx','.mjs','.css'))))
import re
lines=open('docs/agent/rules/backend/TODO.md').read().splitlines()
pat=re.compile(r'`([A-Za-z0-9_./-]+\.(?:go|css|ts|tsx|mjs))`（(\d+)')
tot=0;bad=0
for off,l in enumerate(lines[84:135]):
    for m in pat.finditer(l):
        p,n=m.group(1),int(m.group(2))
        if not os.path.exists(p): bad+=1; print("MISSING",85+off,p); continue
        tot+=1
        a=sum(1 for _ in open(p))
        if a!=n: bad+=1; print("MISMATCH",85+off,p,"doc=",n,"actual=",a)
print("软线块 checked=",tot,"mismatch=",bad)
PY
```

> 该脚本只取「文件名（数字）」形态，因此历史小节里 `573→439` 这类改造前/后写法会被读成第一个数字；上表只统计 `:85-135` 的当前口径块，历史块不参与判定。

## 4. 仍需修的项（处置状态）

| # | 项 | 第一轮判定 | 处置 | 证据 |
|---|---|---|---|---|
| 1 | `frontend/reviewer-checklist.md` 自动覆盖映射末行仍要求前端 reviewer 检查「数据库回滚说明」 | FAIL（项 15） | **已修** | §7-1 |
| 2 | `backend/TODO.md` 软线块 6 处数字过期、其中 2 个文件过 300 软线仍标「已达标」、快照声明与实际不符 | PARTIAL（项 17） | **已修** | §7-2 |
| 3 | `backend/roles.md` 「两者都按路径段匹配」只对 `IsControlPlane` 成立 | 遗留 | **已修** | §7-3 |
| 4 | 根 `AGENTS.md` 与 `docs/node-roles.md` 的 wsl 列填法不同 | 遗留 | **已查清并写准**（结论：两处各有语义，不合并） | §7-4 |
| 5 | `PLAN_HISTORY.md:168`「归档判据见本文件开头」实际指向 `:90` | 遗留 | **已修** | §7-5 |
| 6 | `backend/TODO.md` **第二个**软线块（`## 软线区间里尚未判断边界的文件`，`:138-264`）行数过期：120 个带数字条目中 **65 处**与实测不符，0 个文件缺失 | 第二轮新发现（不在 20 条范围内，本轮未动） | **未修** | §7-6 |

第 6 条不是本轮审计项，且该块自带 `:140`「快照：2026-11-22 复核」标签、正文也写明「本区间的数量会随拆分上升」，因此本轮按「不放宽判据、不越范围」留着；要修就是整块按 `wc -l` 重测，工作量与第一块同量级。


## 5. 本记录的位置与登记说明

- 位置沿用项目已有的验收/记录类文档惯例：`docs/plans/` 下带日期前缀的独立记录（同类先例 `docs/plans/2026-11-29-session-view-loading-repair-acceptance.md`）。
- 没有在 `docs/plans/README.md` 增任何条目：README 是唯一的计划状态索引，`web/tests/agent-docs.test.mjs` 钉住其 Active 口径，本记录不是可执行计划。
- 因 `scripts/check-upstream` 的覆盖判定只看「delta 文件是否被某组的 `files:`/`tests:` 列出」（`scripts/check-upstream/main.go:201-219`、`448`，`diffDelta` 用 `git diff --name-status baseline..HEAD`，只比已提交文件），且 `docs/plans/` 没有前缀型条目（逐文件点名），本记录必须在 `docs/upstream-customizations.yaml` 的 G-BM（`Agent 中立的规则入口与计划索引`，`docs/agent/rules/` 前缀 + `docs/plans/README.md` 点名组）里点名一行，否则提交后门禁转红。提交信息按 AGENTS.md 标 `Scope: G-BM`。
- 本记录不新增定制、不改代码，因此不新增针对性测试；已有 `agent-docs.test.mjs` / `agent-docs-contract.test.mjs` 与 §3-6 的链接检查覆盖它所在的文档面。

## 6. 复核的边界

- 未跑的写操作型脚本：`scripts/mutate.sh`；未 `make build` / `make install` / `deploy-all.sh`，未重启任何节点，未 push、未建 PR。
- 线上核对只用了只读探针：本机 `--version`、`GET /mindfs/api/app/update`、`GET /mindfs/health`、`GET /mindfs/api/nodes`，wsl / fn / pc 的 `GET /health`，以及 `ssh pc "schtasks /query /tn mindfs /xml"`（只查询）。
- §2-5 的 Scope→tag 祖先核对中，10 条早于 Scope 机制的条目无法机器核对，其「已交付」判定依赖计划自身的完成/提案标记。
- 第二轮同样未跑写操作型脚本、未 build / install / deploy、未重启节点、未 push、未建 PR；§7 的线上事实沿用第一轮 §2 的只读探针取值（本轮没有再动任何节点）。

## 7. 第二轮：五处修复与复核（HEAD `be18d731`）

承载提交：`be18d731 docs: 修正文档审计复核发现的五处口径`（`git show --numstat be18d731`：`AGENTS.md 1/1`、`docs/agent/rules/backend/TODO.md 9/7`、`docs/agent/rules/backend/roles.md 2/1`、`docs/agent/rules/frontend/reviewer-checklist.md 1/1`、`docs/plans/PLAN_HISTORY.md 1/1`；5 files changed, 14 insertions(+), 11 deletions(-)）。只改文档，未改代码。

### 7.1 项 15：前端 Reviewer 不再把库/回滚算作本表的活

- 修改前 `docs/agent/rules/frontend/reviewer-checklist.md:32`：「复用检查、跨组件状态归属、用户可见行为**和数据库回滚说明**：reviewer 按本表检查…」
- 现 `:32`：

  > 复用检查、跨组件状态归属与用户可见行为：reviewer 按本表检查并在变更说明中给出依据。库文件与回滚说明不属于本表，见后端 Reviewer 清单。

- 复核命令与输出（HEAD `be18d731`）：

  ```bash
  grep -n "SQLite\|回滚\|handler\|usecase" docs/agent/rules/frontend/reviewer-checklist.md
  # 14:- [ ] 新组件/hook/service 同批提供 Vitest 行为测试；SQLite 变更与回滚说明由后端 Reviewer 清单负责。
  # 32:- 复用检查、跨组件状态归属与用户可见行为：reviewer 按本表检查并在变更说明中给出依据。库文件与回滚说明不属于本表，见后端 Reviewer 清单。
  ```

  `handler` / `usecase` 零命中。文件里只剩两处「回滚」字样，**都显式写成不属于前端本表、移交后端清单**，不再互相矛盾。判定 **PASS**（审计项原文要求「不再残留后端术语」；此处口径是「只以移交形式出现」，若要求字面零出现则本条应记 PARTIAL —— 按原审计项的意图（前端 reviewer 不该背库/回滚）判 PASS）。

### 7.2 项 17：软线块行数按实测刷新，过软线的不再标「已达标」

- 快照声明现 `docs/agent/rules/backend/TODO.md:87-89`：

  > 本区数字由 `wc -l` 于 2026-12-04 实测刷新（复核命令与逐条比对见 `docs/plans/2026-12-04-docs-audit-verification.md`，TODO.md 里写作从该文件出发的相对链接 `../../../plans/2026-12-04-docs-audit-verification.md`）；改动文件时在同一提交里更新数字。「已达标」只用于 **≤300（软线内）** 的文件，越过软线的必须留在待拆条目里并写边界。

- 过软线两条改回待拆条目并写了职责边界（现 `:95`、`:96`）：

  > `- [ ] `server/app/server.go`（377，过软线）— 两组边界：配置归一（`taskConfigFromOptions` / `routerConfigFromOptions`）与「HTTP 服务构造 + 关停等待 + `Start` 主体」（`newWaitAwareServer`）；`StartOptions` 的读取留在配置侧。`
  > `- [ ] `server/app/workspace.go`（460，过软线）— 三组边界：装配与默认值（`sharedServices` + 各 `Set*` + `*Defaults`）、账户工作区（`Workspace` / `knownAccountDirExists` / `validAccountID` / `emptyWorkspace`）、HTTP handler 组装（`NewHTTPHandler`）。`

  边界取自实测结构：`grep -n "^func \|^type " server/app/server.go` → `taskConfigFromOptions:34` / `routerConfigFromOptions:48` / `newWaitAwareServer:75` / `Start:88`；`server/app/workspace.go` → `sharedServices:39`、`Set*` / `*Defaults` 一组（`172-265`）、`Workspace:273` / `knownAccountDirExists:327` / `validAccountID:338` / `emptyWorkspace:371`、`NewHTTPHandler:432`。
- 其余四条只改数字，保留 `[x] … 已达标`（均 ≤300）：现 `:112` `session_fork.go`（166）、`:113` `session_subagents.go`（299）、`:114` `session_turn_identity.go`（182）、`:124` `release_fetch.go`（274）。
- 复核命令与输出（§3-7 脚本改按标题定位块，不再钉死行号）：

  ```bash
  # 软线块 85-137：checked=22 mismatch=0 「已达标」但实际 >300 的条目=0
  wc -l server/internal/agent/pool.go server/internal/agent/proxy/proxy.go
  # 286 server/internal/agent/pool.go
  # 478 server/internal/agent/proxy/proxy.go
  ```

  条目总数没减（22 条仍在），判据没放宽（软线仍是 300、硬线 500、`file-size-baseline.txt` 仍无条目）。判定 **PASS**。

### 7.3 遗留 3-1：`roles.md` 判据写准

- 现 `docs/agent/rules/backend/roles.md:25-26`：

  > `ControlPlanePrefixes()` 供枚举（返回表副本，本身不做匹配），`IsControlPlane(path)` 作判定，判定按路径**段**边界匹配（`path == prefix || strings.HasPrefix(path, prefix+"/")`，`server/internal/nodeinfo/role.go`）；新增控制面端点时…

- 与代码逐字对照：`server/internal/nodeinfo/role.go:156` `func ControlPlanePrefixes() []string { out := make(...); copy(out, controlPlanePrefixes); return out }`（只复制表）；`:166-175` `IsControlPlane` 内 `if path == prefix || strings.HasPrefix(path, prefix+"/")`。判定 **PASS**。

### 7.4 遗留 3-2：两表 wsl 列语义查清（结论：不合并，只把根表列名写准）

- 取值证据（只读）：`GET /mindfs/api/nodes` 的节点名只有 `home` / `pc-wsl` / `fn` / `pc`；四端 health 的 `instanceId` 分别是 `ubuntu` / `721372d9-…` / `97006e75-…` / `pc`。`nnb`、`xiaokubao`、`10178` 都不是节点名。
- 文档内自证：根 `AGENTS.md:21-24` 该列填 `home.xiaokubao.space … / xiaokubao`、`pc.xiaokubao.space / nnb`、`fn.xiaokubao.space / xiaokubao`、`ssh pc → 宿主 / 小哭包（C:\Users\10178）`，且 `AGENTS.md:29`「`/home/nnb/...` 是 WSL 家目录，本机是 `/home/xiaokubao`」——这一列的第二 token 是 **ssh 登录身份**；`docs/node-roles.md:20-24` 的列名是「主机名 / 节点名」，该列填 `home` / `pc-wsl` / `fn` / `pc`——是 **节点名**。
- 结论：两列各有语义，强行统一会丢掉其中一侧信息（根表需要 ssh 登录身份才能执行 `ssh wsl 'systemctl --user restart mindfs'` 这类动作）。故只把根表列名写准：现 `AGENTS.md:19` `| 代号 | 实际是 | 主机名 / ssh 用户 | 节点名 | 单元 | 监听 | 重启 |`，`docs/node-roles.md:20` 保持「主机名 / 节点名」。判定 **PASS**（按「先查语义、按证据决定不合并」的分支，保持现状 + 写清依据）。
- 预算核对（`web/tests/agent-docs.test.mjs:63` 断言 `AGENTS.md <= 8 * 1024`）：`wc -c AGENTS.md` → **8146** ≤ 8192，且该测试实跑通过（§7.5 行 2）。

### 7.5 遗留 3-3：`PLAN_HISTORY.md` 归档判据指路改准

- 现 `docs/plans/PLAN_HISTORY.md:168`：「发布 tag `v0.5.7-2000`（归档判据见**上方快照小节末的「归档判据（2026-11-07 机器核对）」条**），或计划自身已标记为完成/提案。」
- 被指向的判据实存于 `:90`（位于 `## Active 条目执行记录（非状态来源）` 小节末）：「归档判据（2026-11-07 机器核对）：一条计划移入下方历史表的条件是它的**实现提交已落在已发布的 tag 里**」。判定 **PASS**。

### 7.6 第二轮复跑的门禁与自洽检查（HEAD `be18d731`）

| # | 命令 | 退出码 | 关键输出 |
|---|---|---|---|
| 1 | `make check-upstream` | 0 | `✓ 全部通过：3241 个 delta 文件被 514 组完整覆盖`（本轮只改已登记的 5 个文件，delta 计数不变，未新增 yaml 点名） |
| 2 | `cd web && npx vitest run tests/agent-docs.test.mjs tests/agent-docs-contract.test.mjs` | 0 | `Test Files 2 passed (2)` / `Tests 6 passed (6)`（含 §7-4 的 AGENTS.md ≤8 KiB 断言） |
| 3 | `go run ./scripts/scope-id check` | 0 | `✓ 全部通过：514 个组号唯一，计划引用全部已登记`（TODO.md 新增的文档链接里的组号引用不受影响） |
| 4 | `cd web && npx tsc --noEmit` | 0 | 日志仅 1 行 npm `allow-scripts` 警告，无 TS 报错 |
| 5 | 行数机械核对（§3-7 脚本） | 0 | `Go files >500: 0`、`web files >500: 0`；软线块 `checked=22 mismatch=0`；`pool.go 286`、`proxy.go 478` |
| 6 | 相对链接检查（§3-6 脚本） | 0 | `files: 87 links: 225 broken: 0` —— 含 §7-2 新加的 `docs/agent/rules/backend/TODO.md → ../../../plans/2026-12-04-docs-audit-verification.md` |

第二轮新查出的存量问题（§4-6）的量化证据：

```bash
# TODO.md 第二个软线块（标题行 138，下一标题 265）
# checked=120 mismatch=65 missing=0，示例：
#   145 server/internal/channels/feishu/intake_store.go  文档 341  实测 392
#   147 server/internal/kanban/service.go                文档 496  实测 301
#   156 server/internal/api/usecase/session.go           文档 470  实测 353
grep -n "快照：2026-11-22" docs/agent/rules/backend/TODO.md
# 140:> 快照：2026-11-22 复核。…
```

### 7.7 记录提交后复核（HEAD `7825972d`）

§7.6 的门禁取值于记录提交**之前**。本记录更新提交（只含 `docs/plans/2026-12-04-docs-audit-verification.md` 一个 pathspec，120 insertions / 13 deletions）之后全部重跑，退出码都是 0：

| 命令 | 退出码 | 关键输出 |
|---|---|---|
| `make check-upstream` | 0 | `✓ 全部通过：3241 个 delta 文件被 514 组完整覆盖` —— 本轮没有新增 delta 文件，`docs/upstream-customizations.yaml` 未再改动 |
| `go run ./scripts/scope-id check` | 0 | `✓ 全部通过：514 个组号唯一，计划引用全部已登记` |
| `cd web && npx vitest run tests/agent-docs.test.mjs tests/agent-docs-contract.test.mjs` | 0 | `Test Files 2 passed (2)` / `Tests 6 passed (6)` |
| `cd web && npx tsc --noEmit` | 0 | 除 npm 的 `allow-scripts` 警告外 0 行输出 |
| 行数机械核对 + 相对链接检查（同一脚本串跑） | 0 | `Go files >500: 0`、`web files >500: 0`、软线块 `85-137 checked=22 mismatch=0 已达标但>300=0`、`pool.go 286` / `proxy.go 478`、`LINKCHECK files: 87 links: 225 broken: 0`、`AGENTS.md bytes: 8146` |
| `git status --porcelain` | 0 | 空 |

