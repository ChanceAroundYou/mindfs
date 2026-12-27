import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";
import { readGoPackage } from "./go-source.mjs";

test("session-list-node-failure", async () => {
// 2026-10-02 三个缺陷的回归守卫：
//
//   B1 看板/定时任务新建的会话永不进对话列表 —— 根因是那些路径只广播 session.meta.updated，
//      而前端的该 handler 只更新已缓存条目（sessionCacheRef），不碰 multiProjectSessionGroups。
//      session.created 才是「新会话出现了」的信号，前端 handler 会重拉列表。
//   B2 远端节点断联后整个会话列表不更新 —— 零超时。pc 断联是**挂起**不是快速失败
//      （实测 25s 无响应、http_code=000，DNS 失败只要 0.1s），浏览器 fetch 对
//      「连上了但不回话」没有内置超时（≈2 分钟），Promise.all 扇出被它拖死，
//      其余节点的数据回来了也提交不上去。
//   B3 断联节点的会话显示名字但打不开正文 —— 需要显式的「节点不可达」提示。
//
// 纯源码守卫，不依赖浏览器/网络。

// read: web/ 相对（import.meta.dirname 是 web/tests）
const read = (rel) => fs.readFileSync(path.resolve(import.meta.dirname, "..", rel), "utf8");
// readRepo: 仓库根相对（tests → web → 仓库根）
const readRepo = (rel) => fs.readFileSync(path.resolve(import.meta.dirname, "..", "..", rel), "utf8");

// Go 侧按**包**读，不钉文件名：2026-10-16 的 B1–B10 拆分把 appcontext.go /
// http.go / http_sessions.go 切成职责文件，实现没少、只是搬了家。
const httpSessionDomain = readGoPackage("server/internal/api");
const appcontext = httpSessionDomain;
const scheduled = readGoPackage("server/internal/scheduled");
const api = read("src/services/api.ts");
const realtime = read("src/app/useRealtimeEvents.ts");
const app = read("src/App.tsx");
const sessionList = read("src/components/SessionList.tsx");
const nodeBadge = read("src/components/NodeBadgeHeader.tsx");

// ---------------------------------------------------------------------------
// B1：所有建会话路径都发 session.created
// ---------------------------------------------------------------------------

// 建会话的三个入口（看板 AppContext、WS、scheduled）都必须广播。
assert.match(
  appcontext,
  /func \(s \*AppContext\) BroadcastSessionCreated\(rootID string, sess \*session\.Session\)/,
  "AppContext must own the session.created broadcast so non-HTTP paths can reach it",
);
assert.match(
  appcontext,
  /Type: "session\.created"/,
  "BroadcastSessionCreated must emit session.created — meta.updated never adds a list row",
);
assert.match(
  appcontext,
  /s\.BroadcastSessionMetaUpdated\(exec\.RootID, created\)\s*\n\s*s\.BroadcastSessionCreated\(exec\.RootID, created\)/,
  "EnsureAgentSession (kanban) must broadcast session.created right after meta.updated",
);
// 2026-11 scheduled path (commit 8600fb17 "feat(scheduled): 定时任务仅运行已保存 Workflow 版本",
// Scope: G-UJ（原 G-TB）: 「删除调度包遗留的回合广播接口与死分支，由 Workflow Run 轨迹承担回合身份。」
// 定时任务不再自己创建会话/发广播，而是委托已发布 Workflow 版本；会话在 Workflow 节点执行时创建。
//
// (a) server/internal/scheduled/tasks_runner.go:125
//     if err := s.workflowRunner.RunSavedWorkflow(ctx, current.RootID, current.WorkflowID, current.WorkflowVersionID); err != nil {
assert.match(
  scheduled,
  /s\.workflowRunner\.RunSavedWorkflow\(ctx, current\.RootID, current\.WorkflowID, current\.WorkflowVersionID\)/,
  "scheduled runner must dispatch only through RunSavedWorkflow with the pinned published version (task.WorkflowID/WorkflowVersionID); protects: 定时任务只能跑已发布的 Workflow 版本",
);
// (a, identity) server/internal/scheduled/tasks_service.go:57-58
//     type WorkflowRunner interface {
//         RunSavedWorkflow(ctx context.Context, rootID, workflowID, versionID string) error
assert.match(
  scheduled,
  /type WorkflowRunner interface \{[\s\S]*?RunSavedWorkflow\(ctx context\.Context, rootID, workflowID, versionID string\) error/,
  "WorkflowRunner contract must pin workflowID+versionID so the scheduler cannot dispatch an unpinned/ad-hoc graph; protects: 定时任务只能跑已发布的 Workflow 版本",
);
//
// (b) deliberate removal — scheduled package must not own session/turn broadcasting.
// "删除调度包遗留的回合广播接口与死分支，由 Workflow Run 轨迹承担回合身份。" (8600fb17)
assert.doesNotMatch(
  scheduled,
  /BroadcastSessionCreated|BroadcastSessionMetaUpdated/,
  "scheduled package no longer owns session/turn broadcasting (deliberate: 8600fb17 \"feat(scheduled): 定时任务仅运行已保存 Workflow 版本\" — 删除调度包遗留的回合广播接口与死分支，由 Workflow Run 轨迹承担回合身份); protects: 定时任务跑起来的会话要出现在对话列表 / 定时任务只能跑已发布的 Workflow 版本",
);
//
// (c) the same session.created signal the UI needs now comes from workflow node execution.
// server/internal/api/appcontext_workflow.go:147
//     s.BroadcastSessionCreated(exec.RootID, created)
assert.match(
  appcontext,
  /s\.BroadcastSessionMetaUpdated\(exec\.RootID, created\)\s*\n\s*s\.BroadcastSessionCreated\(exec\.RootID, created\)/,
  "workflow node session creation must emit session.created (same signal as before) with the run's root id; protects: 定时任务跑起来的会话要出现在对话列表",
);

// 已有的 fork 路径仍要能用同一份 payload 构造（不重复造一份形状）。
assert.match(
  httpSessionDomain,
  /func sessionListResponse\(s \*session\.Session, resolvedShell string\) map\[string\]any/,
  "the list-row payload must be a package-level function so AppContext can reuse it",
);
assert.match(
  httpSessionDomain,
  /Type: "session\.created",\s*\n\s*Payload: map\[string\]any\{\s*\n\s*"root_id": req\.RootID,\s*\n\s*"session": h\.sessionListResponse\(out\.Session\),/,
  "the fork path must keep emitting session.created with the same payload shape",
);

// 坑：AppContext 侧没有 HTTPHandler，shell 的解析必须能独立走。
assert.match(
  httpSessionDomain,
  /func \(s \*AppContext\) ResolveCommandShell\(\) string/,
  "the command shell resolution must be reachable from AppContext, not only from HTTPHandler",
);

// ---------------------------------------------------------------------------
// B2：请求不设客户端超时（用户 2026-12-23 明确要求放开）
// ---------------------------------------------------------------------------

// 释放 Agent 会话、fork 会话等用户显式触发的长操作不应被客户端 deadline 提前判失败。
assert.doesNotMatch(
  api,
  /NODE_REQUEST_TIMEOUT_MS|RequestTimeoutError|fetchWithDeadline|withRequestDeadline|normalizeAbortError/,
  "no client-side request deadline/timeout wrapper may come back into the shared fetch layer",
);

// protected 出口允许只读切换通道，普通业务请求仍不注入超时 signal。
for (const fn of ["fetchJSON", "fetchMaybeJSON", "protectedFetch", "protectedJSON"]) {
  const start = api.indexOf(`export async function ${fn}`);
  assert.ok(start > 0, `${fn} must exist in services/net/api.ts`);
  const body = api.slice(start, start + 1800);
  assert.match(body, /(?:await )?(?:fetch|fetchNodeRead)\(input, (init|requestInit)(?:, mode)?\)/, `${fn} must fetch without a timeout wrapper`);
}

// 重试仍保留两次延迟补重试，但不再宣称有 deadline 上界。
assert.match(
  api,
  /const NODE_RETRY_DELAYS_MS = \[400, 1200\];/,
  "node retry keeps its two delayed attempts",
);

// ---------------------------------------------------------------------------
// B1 前端：created 走合并窗口，且真的重拉列表
// ---------------------------------------------------------------------------

assert.match(
  realtime,
  /"session\.created":[\s\S]*?scheduleMultiProjectSessionReload\(realtimeEventNode\(payload\)\);/,
  "session.created must trigger a list reload (that's the whole point of the event)",
);
assert.doesNotMatch(
  realtime,
  /"session\.created":[\s\S]*?scheduleMultiProjectSessionReload\(realtimeEventNode\(payload\)\);[\s\S]{0,400}?void loadMultiProjectSessionGroups\(\);/,
  "session.created must not also fire an un-debounced reload — it is now emitted by every session-creating path",
);
assert.match(
  app,
  /const scheduleMultiProjectSessionReload = useCallback\(\(nodeId\?: string\) => \{[\s\S]*?\}, MULTI_PROJECT_RELOAD_DEBOUNCE_MS\);/,
  "App must expose a debounced multi-project reload scheduler",
);
assert.match(
  app,
  // 字面量类型标注与取值必须一致：该常量由 useAppStateLayer 返回，没有标注就会被
  // 拓宽成 number，下游 useAppSessionLayer 的签名（按原 App 推断为 300）会 TS2322。
  /const MULTI_PROJECT_RELOAD_DEBOUNCE_MS: (\d+) = \1;/,
  "the debounce window must be a named constant",
);

// ---------------------------------------------------------------------------
// B3：断联节点要显式提示，而不是让会话看着像坏了
// ---------------------------------------------------------------------------

// 会话侧：合并时给失败节点的分组打标。
assert.match(
  app,
  /if \(failedNids\.has\(nid\)\) \{[\s\S]*?merged\.push\(\{ \.\.\.g, _unreachable: true \} as MultiProjectSessionGroup\);/,
  "a group kept from a failed node must be marked unreachable, not silently presented as fresh",
);
// 类型上要真的有这个字段。
assert.match(
  read("src/app/appSession.ts"),
  /_unreachable\?: boolean;/,
  "MultiProjectSessionGroup must declare the _unreachable flag",
);
// 渲染侧要把标记显示出来。
assert.match(
  sessionList,
  /const groupUnreachable = \(group as any\)\._unreachable === true;/,
  "SessionList must read the unreachable flag",
);
assert.match(
  sessionList,
  /notice=\{groupUnreachable \? t\("sessionList\.nodeUnreachable"\) : undefined\}/,
  "SessionList must show the notice on the group header",
);
assert.match(
  nodeBadge,
  /notice\?: string;/,
  "NodeBadgeHeader must accept a notice",
);
assert.match(
  nodeBadge,
  /\{notice \? \([\s\S]*?\{notice\}[\s\S]*?\) : null\}/,
  "NodeBadgeHeader must render the notice next to the badge",
);

// 提示要收成叹号、点了才出文字（用户 2026-10-05）。
// 原来那段文字常驻在项目名旁边，一屏几十个项目时噪声压过信息 —— 而「有没有
// 问题」扫一眼叹号就够了，说明是点开才要的东西。
assert.match(
  nodeBadge,
  /onClick=\{\(\) => setNoticeOpen\(\(v\) => !v\)\}/,
  "the notice must be clickable — the explanation opens on demand",
);
assert.doesNotMatch(
  nodeBadge,
  /title=\{notice\}[\s\S]{0,400}?fontSize: "10px"[\s\S]{0,200}?\{notice\}[\s\S]{0,200}?<\/span>\s*\)\s*:\s*null\}[\s\S]{0,400}var\(--text-secondary\)/,
  "the notice text must not sit permanently next to the project name (that is the noise being removed)",
);
// 叹号本身要是个真按钮（可聚焦、有点击语义），不是装饰性 span。
assert.match(
  nodeBadge,
  /aria-label=\{notice\}[\s\S]{0,200}?aria-expanded=\{noticeOpen\}/,
  "the marker needs button semantics so it is reachable by keyboard and announced",
);

// 工作台侧：失败节点要报出来。
assert.match(
  read("src/shared/workspaceBoardTypes.ts"),
  /unreachableNodes: Array<\{ id: string; name: string \}>;/,
  "the board must expose which nodes it could not reach",
);

// 两条提示都要有中英文，且 workspace 那条带占位符。
const zh = read("src/i18n/locales/zh-CN.ts");
const en = read("src/i18n/locales/en-US.ts");
assert.match(zh, /"sessionList\.nodeUnreachable": "[^"]+"/, "zh-CN needs the session-list notice");
assert.match(en, /"sessionList\.nodeUnreachable": "[^"]+"/, "en-US needs the session-list notice");
assert.match(zh, /"task\.workspaceNodeUnreachable": "[^"]*\{names\}[^"]*"/, "zh-CN needs the workspace notice with a placeholder");
assert.match(en, /"task\.workspaceNodeUnreachable": "[^"]*\{names\}[^"]*"/, "en-US needs the workspace notice with a placeholder");

console.log("session-list-node-failure.test.mjs: OK");
});
