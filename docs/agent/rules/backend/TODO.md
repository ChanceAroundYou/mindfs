# 后端存量事项

> 规则见 [file-size.md](file-size.md)：软 300 / 硬 500，覆盖 `server/` 与 `cli/` 的所有手写
> Go 文件（**含测试**）。超线存量的机器可读清单是
> [file-size-baseline.txt](file-size-baseline.txt)，由 `TestAllGoFilesStayBelowTheHardLine`
> 执行棘轮；本文件保留人工拆分安排与历史记录。新代码不进来 —— 新代码立即适用 500 行硬线。

## 超硬线（>500）—— 2026-10-16 首轮清零（历史记录）

`backend-file-size-300-500.md` 的 B1–B10 拆完全部存量；当天晚些的硬线清零轮又把最后两个
例外也拆了。那一轮结束时 `server/` 与 `cli/` 下无手写 Go 文件超过 500 行。**这个状态没有保持住**——
2026-11-22 复核见下方小节（历史记录）；当前超线清单以 2026-12-03 的
[file-size-baseline.txt](file-size-baseline.txt) 为准，该两目录下已无 >500 行 Go 文件。
门禁只遍历 `cli/` 与 `server/`，仓库根的 `internal/` 不在其中。历史去向：

| 文件 | 改造前 | 现在 | 去向 |
|---|---|---|---|
| `cli/cmd/mindfs.go` | 1059 | 331 | B10 拆成同包职责文件 |
| `server/internal/gitview/worktree_finish.go` | 1040 | 78 | B10 → `worktree_merge.go` 等 |
| `server/internal/gitview/gitview.go` | 933 | 314 | B10 |
| `server/internal/scheduled/tasks.go` | 661 | 96 | B10 → `tasks_runner.go` |
| `server/internal/gitview/gitview_history.go` | 653 | 1 | B10（只剩包声明） |
| `server/internal/fs/shared_watcher.go` | 630 | 165 | B10 |
| `server/internal/gitview/worktree_finish_test.go` | 779 | 50 | B10 |
| `server/internal/gitview/gitview_test.go` | 517 | — | B10 已并入其它测试文件（该文件现已不存在） |
| `server/internal/agent/codex/importer_tool_calls.go` | 850 | 442 | 硬线清零轮拆成 `importer_tool_call_javascript.go` / `importer_tool_call_output.go` |
| `server/internal/mindfs/worktree_finish_stage.go` | 689 | 299 | 随 MindFS 包拆分（B6）落地；文件后来已整体删除 |

维护方式：新超线文件直接进本表并当批清掉，不要重建「批次」列 —— 批次是那轮改造的临时刻度。

### 2026-11-22 复核：硬线再次被突破

`MindFS` 与 `/api` 在 11-14 之后的扩张重新越过了 500 行（这几轮都没登记进本表）。复核时全仓
有 21 个手写 Go 文件（含测试）超线；本轮维护拆掉 4 个最大的：

| 文件 | 拆前 | 现在 | 去向 |
|---|---|---|---|
| `server/internal/mindfs/activity_service_test.go` | 998 | 493 | `activity_service_summary_test.go`（177）/ `activity_service_direct_test.go`（180）/ `activity_service_status_test.go`（181） |
| `server/internal/mindfs/task_store_convert_stages.go` | 888 | 454 | `task_store_convert_legacy_graph.go`（448） |
| `server/internal/mindfs/activity_route_apply.go` | 672 | 444 | `activity_route_reply.go`（228）+ `activity_route_deliver.go`（92，2026-11-23 第二轮） |
| `server/internal/mindfs/router_brief.go` | 643 | 292 | `router_brief_views.go`（361） |

拆法全部是纯移动（无行为改动），`go build ./...` 通过，`go test ./server/internal/mindfs/`
全包绿。

**以下 16 项是 2026-11-22 的历史快照，已被 2026-12-03 基线取代，不要按它排期：**

- [ ] `server/internal/mindfs/activity_store.go`（640）
- [ ] `server/internal/mindfs/router_tools.go`（627）
- [ ] `server/internal/api/usecase/session_prompt_test.go`（589）
- [x] `server/internal/mindfs/task_store_workflow_runs.go`（573→439，2026-11-23 把建表/补列/历史重建拆到 `task_store_workflow_run_schema.go`）
- [ ] `server/internal/mindfs/activity_service.go`（563）
- [ ] `server/internal/mindfs/router_coordinate_turn.go`（572）
- [ ] `cli/cmd/startup.go`（560）
- [ ] `server/internal/mindfs/router_route_test.go`（559）
- [ ] `server/internal/mindfs/activity_store_test.go`（551）
- [ ] `server/internal/mindfs/router_event_sources_test.go`（544）
- [ ] `server/internal/mindfs/service_completion_verifier.go`（541）
- [ ] `server/cmd/mindfs-server/main.go`（538）
- [ ] `server/internal/mindfs/router_event_store.go`（533）
- [ ] `server/internal/mindfs/workflow_node_executor.go`（525）
- [ ] `server/internal/update/service_test.go`（502）

### 2026-12-03 复核：改为棘轮基线（当前口径）

2026-11-22 之后没有继续执行硬线，实际超线文件增至 **51 个**（32 个生产、19 个测试）。
2026-12-03 把 MindFS 的建表语句抽到 `schema.go` 后，`router_store.go`（556 → 488）
降到线下并从基线删除；同轮按职责拆出 `workflow_meta_store.go` / `service_ports.go` /
`activity_prompt_store.go` / `router_event_lifecycle.go`，四个原文件全部降到线下；
同一轮又把 8 个超线测试文件按场景拆成兄弟测试文件（activity_store / router_event_store /
router_turn_settled / router_workflow_publish / service_completion_verifier /
router_event_sources / router_route / workflow_parameters），原文件全部降到线下。
随后 8 个 MindFS 生产文件按职责拆出匹配/校验/回合/端口/规格/步骤/证据/启动/信封兄弟文件。
api / api/usecase 批次（传输守卫、节点接管、会话开关提示、SendMessage 收尾、worktree 状态与
生命周期测试）之后，controlsync 的 9 个超线文件也按职责拆开；app / cli / server cmd 的 8 个文件随后拆分；
最后 5 个（agent pool、proxy provider-switch、nodes store、update service test）也按职责拆开。
现为 **0 个，基线清零**。
逐条清单在 [file-size-baseline.txt](file-size-baseline.txt)：`TestAllGoFilesStayBelowTheHardLine`
（`server/internal/api/workspace_test.go`）读它执行棘轮——
基线内文件只能保持或变短，基线外文件一律 ≤500，基线过期（文件变短/消失但没改基线）同样失败。
之前该测试的阈值是 4,000 行，所以「500 行硬线」在 Go 侧一直没有真正执行；现在这套口径取代它。

该子轮次只补门禁与登记，不改历史拆分涉及的生产文件。后续 burn-down 每拆一个文件，同提交下调基线行。

## 软线区间（300–500）—— 下次动它时顺手拆

> 本区数字由 `wc -l` 于 2026-12-04 实测刷新（复核命令与逐条比对见
> [2026-12-04-docs-audit-verification.md](../../../archive/plans/2026-12-04-docs-audit-verification.md)）；
> 改动文件时在同一提交里更新数字。「已达标」只用于 **≤300（软线内）** 的文件，越过软线的必须留在待拆条目里并写边界。

不要求一次清完。判据是「超过软线就判断职责边界并记录拆分安排」，
所以每项都附上**已看过的边界**，下次动这个文件时照着拆，不用重新想。

- [ ] `server/internal/agent/codex/session_events.go`（337）— 下次修改压缩事件时把条目识别、阶段判断和完成回调移到同包文件，流循环保留顺序和中断处理。
- [ ] `server/internal/api/usecase/session_send.go`（496）— 下次调整流事件时抽出发送回调与历史记录，保留回合收尾和重试顺序。
- [ ] `server/internal/api/usecase/session_subagent_stream.go`（373）— 下次修改子会话流时将辅助时间线记录移出实时转发，沿用主会话的压缩完成判定。
- [ ] `cli/cmd/autostart.go` — 启动/自引导一条线，可按平台（systemd / launchd / windows）拆。
- [ ] `server/app/server.go`（377，过软线）— 两组边界：配置归一（`taskConfigFromOptions` / `routerConfigFromOptions`）与「HTTP 服务构造 + 关停等待 + `Start` 主体」（`newWaitAwareServer`）；`StartOptions` 的读取留在配置侧。
- [ ] `server/app/workspace.go`（460，过软线）— 三组边界：装配与默认值（`sharedServices` + 各 `Set*` + `*Defaults`）、账户工作区（`Workspace` / `knownAccountDirExists` / `validAccountID` / `emptyWorkspace`）、HTTP handler 组装（`NewHTTPHandler`）。
- [x] `server/internal/agent/acp/elicitation.go`（260 行，已达标）
- [x] `server/internal/agent/acp/importer.go`（225 行，已达标）
- [x] `server/internal/agent/claude/session_models.go`（62 行，已达标）
- [x] `server/internal/agent/claude/session_tool_results.go`（283 行，已达标）
- [x] `server/internal/agent/claude/session_tool_summaries.go`（201 行，已达标）
- [x] `server/internal/agent/codex/session_tools.go`（211 行，已达标）
- [ ] `server/internal/agent/config.go`（334，B2 已拆一轮）— 剩装载/合并一条线，可按「装载」「合并」再拆。
- [ ] `server/internal/agent/fold/first_forward_state.go`（385）— 下次将留存记录的索引与恢复移出会话内状态。
- [ ] `server/internal/agent/proxy/agy_native_test.go`（307）— 下次将进程绑定与重新绑定测试单独归组。
- [ ] `server/internal/api/http_routes.go`（362）— 下次将 Agent 数据面路由按域独立注册。
- [ ] `server/internal/agent/pool.go`（392）— 下次把会话打开后的归属登记与竞争处理拆到同包文件。
- [ ] `server/internal/agent/pool_open.go`（415）— 已拆出 AGY 网关和原生钩子。下次按协议拆分适配器参数组装。
- [ ] `server/internal/agent/fold/pointer.go`（344）— 下次把首次精简卡片与回读提示一起拆出。
- [ ] `server/internal/agent/proxy/proxy.go`（491）— 下次把普通代理请求处理从监听与注册流程拆出。
- [ ] `server/internal/agent/proxy/live_compact_readback.go`（305）— 下次把回读统计与信号更新从 HTTP 处理拆出。
- [ ] `server/internal/agent/probe_run.go`（333，B2 已拆一轮）— 探测执行：可按 configured / installed 两条线拆。
- [ ] `server/internal/agent/proxy/live_compact_wire_test.go`（336）— Phase A 的解析/哈希测试；可按「解析与配对」「drift 哈希」两条线拆。
- [ ] `server/internal/agent/proxy/live_compact_proxy_test.go`（454）— 代理层集成测试；可按「模式与透传」「队列/并发」两条线拆。
- [ ] `server/internal/agent/proxy/proxy.go`（458）— 已拆出会话状态。下次修改时将压缩信号处理与请求转发分开。
- [x] `server/internal/agent/probe_status_query.go`（232 行，已达标）
- [x] `server/internal/api/agent_api_provider_files.go` — JSON family (read/writeJSONObject + normalize* + ensureJSONObject) 拆出 `agent_api_provider_json.go`；YAML/env/model/URL/managed-block 留原文件。
- [ ] `server/internal/api/usecase/git_worktree.go` — worktree 生命周期（建/删/收尾）。
- [x] `server/internal/api/usecase/session_fork.go`（166 行，已达标）
- [x] `server/internal/api/usecase/session_subagents.go`（299 行，已达标）
- [x] `server/internal/api/usecase/session_turn_identity.go`（182 行，已达标）
- [ ] `server/internal/commandexec/process_windows.go` — Windows 进程树；平台相关，凑巧超线。
- [x] `server/internal/commandexec/runner.go`（154 行，已达标）
- [x] `server/internal/fs/registry.go`（258 行，已达标）
- [x] `server/internal/pins/store.go`（205 行，已达标）
- [ ] `server/internal/preferences/store.go` — 偏好存储（全账户共享）。
- [ ] `server/internal/session/manager_aux_reads.go` — aux 表读路径。
- [ ] `server/internal/session/manager_exchanges.go` — exchange 表读写。
- [ ] `server/internal/session/manager_search.go` — 正文搜索。
- [ ] `server/internal/session/manager_sqlite.go` — schema 与迁移。
- [x] `server/internal/update/release_fetch.go`（274 行，已达标）

测试文件同样按此口径登记（软线是判据，不是清理项）：

- [ ] `server/app/workspace_test.go` — 按「共享契约 / 账户分区」两组拆。
- [ ] `server/internal/agent/codex/session_test.go` — 按发送 / 导入 / 工具分组。
- [ ] `server/internal/api/http_tasks_finish_test.go` — 按 finish 的正常/异常路径拆。
- [ ] `server/internal/api/usecase/session_identity_dedup_test.go` — 按身份判重的各分支拆。
- [ ] `server/internal/auth/auth_test.go` — 按 store 的三个职责文件对齐拆（B2 已拆源码）。
- [ ] `server/internal/commandexec/runner_test.go` — 按平台 / 超时 / 取消拆。
- [ ] `server/internal/mindfs/worktree_finish_dispatch_test.go` — 按派发路径拆。
- [ ] `server/internal/pins/store_test.go` — 按账户分区 / 回填拆。
- [ ] `server/internal/update/service_test.go` — 按拉取 / 校验 / 安装三段对齐 B2 拆出的源码文件拆。

## 软线区间里尚未判断边界的文件（下次动它时补上边界）

> 快照：2026-11-22 复核。拆分轮会把 500+ 的文件拆成两个 300+ 的文件，所以本区间的数量会随拆分**上升** ——
> 这是软线的正常形态（软线是判据，不是清理项）。下列文件还没写过拆分安排，
> 动到它们时按上面同款格式补一行「已看过的边界」。

- [ ] `server/internal/api/http_workflows_test.go`（499）
- [ ] `server/internal/channels/feishu/intake_store.go`（341）— 去重账本与活跃目标共用一个 JSON 文件与同一把锁；下次动它时按「去重」（Seen/Claim/Record/SetStatus）与「活跃目标」（Set/Active/Clear ActiveTarget）两组拆，`saveLocked`/`pruneLocked` 留其中一处由另一文件调用。
- [ ] `server/internal/agent/fold/engine.go`（473）— 已拆出折叠结果结构。下次修改时将候选提交与归档校验拆分。
- [ ] `server/internal/mindfs/service.go`（496）
- [ ] `server/internal/mindfs/router_coordinate_recovery_test.go`（491）
- [ ] `server/internal/mindfs/workflow_recovery.go`（485）
- [ ] `server/internal/mindfs/router_coordinate_test.go`（481）
- [ ] `server/internal/mindfs/router_event_brief_test.go`（478）
- [ ] `server/internal/mindfs/workflow_review_fixes_test.go`（474）
- [ ] `server/internal/mindfs/workflow_store.go`（474）
- [ ] `server/internal/api/http_workflows.go`（473）
- [ ] `server/internal/mindfs/workflow_runtime.go`（473）
- [ ] `server/internal/api/usecase/session.go`（470）
- [ ] `server/internal/mindfs/workflow_runtime_test.go`（468）
- [ ] `server/internal/mindfs/router_event_sources.go`（464）
- [ ] `server/internal/mindfs/router_shadow_test.go`（463）
- [ ] `server/internal/mindfs/router_event_store_test.go`（461）
- [ ] `server/internal/mindfs/router_service.go`（457）
- [ ] `server/internal/agent/proxy/proxy_test.go`（456）
- [ ] `server/internal/api/appcontext_workflow_test.go`（455）
- [ ] `server/internal/mindfs/workflow_worktree_lifecycle_test.go`（455）
- [ ] `server/internal/mindfs/router_workflow_publish_test.go`（450）
- [ ] `server/internal/mindfs/workflow_executor.go`（449）
- [ ] `server/internal/mindfs/task_store_convert_legacy_graph.go`（448）
- [ ] `server/internal/mindfs/task_store_workflow_comments.go`（448）
- [ ] `server/internal/mindfs/router_event_brief.go`（443）
- [ ] `server/internal/mindfs/service_activities.go`（443）
- [ ] `server/internal/mindfs/router_coordinate.go`（440）
- [ ] `server/internal/api/stream_hub.go`（437）
- [ ] `server/internal/mindfs/service_activities_summary.go`（437）
- [ ] `server/internal/mindfs/service_archive_test.go`（434）
- [ ] `server/internal/mindfs/workflow_worktree_merge_test.go`（430）
- [ ] `server/internal/api/http_workflow_agent.go`（429）
- [ ] `server/internal/mindfs/router_types.go`（429）
- [ ] `server/internal/mindfs/worktree_finish_test.go`（425）
- [ ] `server/internal/api/usecase/external_sessions_test.go`（420）
- [ ] `server/internal/api/usecase/fs_git_test.go`（417）
- [ ] `server/internal/mindfs/task_store_workflow_node_runs.go`（414）
- [ ] `server/internal/api/agent_api_provider_sync_ops.go`（409）
- [ ] `server/internal/mindfs/router_store.go`（405）
- [ ] `server/internal/agent/acp/process_lifecycle.go`（405）
- [ ] `server/internal/mindfs/router_r0_audit_test.go`（402）
- [ ] `server/internal/mindfs/task_store.go`（402）
- [ ] `server/internal/api/usecase/session_list.go`（401）
- [ ] `server/internal/gitview/worktree_merge.go`（400）
- [ ] `server/internal/mindfs/workflow_engine.go`（398）
- [ ] `server/internal/api/appcontext_task_prompt_test.go`（396）
- [ ] `server/internal/mindfs/service_outbox.go`（395）
- [ ] `server/internal/mindfs/workflow_loop_test.go`（392）
- [ ] `server/internal/agent/acp/session_event_test.go`（390）
- [ ] `server/internal/api/ws_session_message.go`（390）
- [ ] `server/internal/mindfs/router_supervision.go`（388）
- [ ] `server/internal/agent/conformance/probe.go`（387）
- [ ] `server/internal/agent/acp/elicitation_test.go`（385）
- [ ] `server/internal/api/appcontext_workflow.go`（385）
- [ ] `server/internal/api/http_sessions_list.go`（385）
- [ ] `server/internal/mindfs/worktree_finish.go`（384）
- [ ] `server/internal/api/usecase/session_hygiene.go`（382）
- [ ] `server/internal/api/usecase/session_command_shell.go`（381）
- [ ] `server/internal/mindfs/workflow_agent_ops.go`（381）
- [ ] `server/internal/api/router_runtime.go`（378）
- [ ] `server/internal/api/ws.go`（376）
- [ ] `server/internal/mindfs/workflow_completion_test.go`（373）
- [ ] `server/internal/mindfs/workflow_driver_loop.go`（373）
- [ ] `server/internal/api/usecase/session_subagent_stream_test.go`（371）
- [ ] `server/internal/mindfs/router_supervision_direct_test.go`（370）
- [ ] `server/internal/mindfs/router_node_admin_test.go`（369）
- [ ] `server/internal/mindfs/workflow_agent_ops_test.go`（368）
- [ ] `server/internal/api/http_tasks.go`（362）
- [ ] `server/internal/agent/claude/session_models_helpers.go`（361）
- [ ] `server/internal/channels/feishu/service.go`（361）
- [ ] `server/internal/mindfs/router_brief_views.go`（361）
- [ ] `server/internal/api/appcontext_activity_test.go`（360）
- [ ] `server/internal/mindfs/workflow_lifecycle_guards_test.go`（357）
- [ ] `cli/cmd/startup_config_test.go`（356）
- [ ] `server/internal/api/http_router.go`（354）
- [ ] `server/internal/api/http_workflow_authoring.go`（354）
- [ ] `server/internal/agent/claude/session_task_test.go`（353）
- [ ] `server/internal/mindfs/workflow_task_worktree_test.go`（351）
- [ ] `server/internal/agent/fold/anthropic/equivalence_test.go`（350）
- [ ] `server/internal/agent/claude/session_messages_tasks.go`（345）
- [ ] `server/internal/mindfs/types.go`（343）
- [ ] `server/internal/api/ws_test.go`（341）
- [ ] `server/internal/agent/claude/importer_transcript_test.go`（339）
- [ ] `server/internal/mindfs/workflow_validate.go`（337）
- [ ] `server/internal/agent/proxy/live_compact_fold_request.go`（317）— 已拆出会话快照与估算校准。下次修改时将归档引用收集独立。
- [ ] `server/internal/api/usecase/candidates_file_skill.go`（334）
- [ ] `server/internal/api/usecase/session_lifecycle_test.go`（334）
- [ ] `server/internal/scheduled/tasks_runner.go`（333）
- [ ] `server/internal/api/agent_api_provider_codex.go`（332）
- [ ] `server/internal/mindfs/service_activity_summary_test.go`（332）
- [ ] `server/internal/mindfs/task_store_migrate.go`（332）
- [ ] `server/internal/agent/fold/ledger_test.go`（331）
- [ ] `server/internal/agent/fold/ledger.go`（330）
- [ ] `server/internal/api/usecase/fs_git.go`（330）
- [ ] `server/internal/api/usecase/session_hygiene_wire_test.go`（330）
- [ ] `server/internal/mindfs/activity_service_turns.go`（330）
- [ ] `server/internal/agent/fold/engine_test.go`（329）
- [ ] `server/internal/api/usecase/session_worktree_ownership_test.go`（328）
- [ ] `server/internal/mindfs/router_supervision_tools.go`（327）
- [ ] `server/internal/mindfs/service_completion.go`（325）
- [ ] `server/internal/agent/conformance/conformance.go`（323）
- [ ] `server/internal/api/usecase/session_hygiene_test.go`（323）
- [ ] `server/internal/api/agent_config_shared_test.go`（319）
- [ ] `server/internal/session/manager_meta.go`（318）
- [ ] `server/internal/mindfs/workflow_comments_test.go`（317）
- [ ] `server/internal/agent/fold/config.go`（312）
- [ ] `server/internal/mindfs/workflow_recovery_test.go`（309）
- [ ] `server/internal/api/http_workflow_agent_test.go`（308）
- [ ] `server/internal/api/usecase/external_sessions_live_tail_test.go`（308）
- [ ] `server/internal/api/usecase/fs_managed_dirs_helpers.go`（308）
- [ ] `server/internal/api/usecase/session_subagent_cancel_test.go`（307）
- [ ] `server/internal/gitview/worktree_merge_test.go`（307）
- [ ] `server/internal/session/manager_pending_test.go`（307）
- [ ] `server/internal/agent/claude/importer_transcript.go`（304）
- [ ] `server/internal/mindfs/workflow_test.go`（304）
- [ ] `server/internal/mindfs/acceptance_items_test.go`（302）
- [ ] `server/internal/session/manager_session_list.go`（302）
- [ ] `server/internal/mindfs/task_store_comments.go`（301）

## 论证过边界、本轮及以后都不再拆

（空 —— 2026-10-16 硬线清零轮后无此类条目。原先两条例外都已不再超线：

- `server/internal/agent/codex/importer_tool_calls.go` 850 → 442（后续又拆到 194）。当年的结论是「按**工具类型**
  拆会把同一个 switch 切成三份」，这条仍然成立，所以那个 switch 原样留着；拆的是**按工具**
  切出的三块互不调用的代码（JS 字面量解析 / patch 文本与输出解析），见 G-GK。
- `server/internal/mindfs/worktree_finish_stage.go` 689 → 299，随 MindFS 包拆分（B6）落地；该文件后来已整体删除。

要再拆 `importer_tool_calls.go` 的前置仍是把 `normalizeXxx` 抽成表驱动，那是独立一轮；
现在它已在硬线内，不再有必须拆的压力。）

## 真 TODO（与拆文件无关，已清）

- [x] `server/internal/api/agent_config.go` 与同包 `*_env.go` / `*_backup.go` /
      `*_switch.go` 的身份校验/备份/切换错误。原本全部是 `errors.New("backup id required")`
      之类的英文裸 error，虽然部分已有 `apperr.Wrap` 用法，但校验/查找分支完全绕过了
      apperr 中文消息层 —— 原样进 `respondError` payload，用户看到英文原文。
      2026-10-16 走完 `apperrInvalid(...)` 助手，统一成
      `&apperr.Error{Code: "invalid_request", Message: <中文>}`，`errAgentConfigConflict`
      哨兵改成中文字符串；所有消息翻译成中文，并保持 `errors.Is` 语义不变（测试绿）。

长期约束见同目录规则文档；历史拆分记录保留在对应计划和提交记录中。
