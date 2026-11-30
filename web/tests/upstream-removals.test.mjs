import assert from "node:assert";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

test("upstream-removals", async () => {
// 上游裁剪面的「复活检测」：这些文件是我们从上游删掉的（git status=D），
// 合上游时最容易被上游版本静默带回来 —— 而带回来的东西在文件级 diff 里看不出来
// （它只是"没差异了"），所以必须有一条直接看磁盘的测试钉住。
//
// 每组都对应一个具体的坏法：
//   1 被删文件复活       → 能力/UI 回来了，且当年删它们的理由（见 yaml 的 why）没人再看
//   2 悬空引用           → 复活了一半，或本地代码又指回已删模块
//   3 替代实现消失       → 删干净了但替代品丢了，功能整体归零（比复活更糟）





// 本测试跨出 web/ 看 server/ 与 cli/，故要的是仓库根（web/tests/ 往上三层）
const root = path.resolve(fileURLToPath(import.meta.url), "../../..");

// 1) 上游编排体系（G-Y）：任务组 / 编排调度 / 会话清理，已被「任务自带流水」取代
const REMOVED_ORCHESTRATION = [
  "cli/cmd/task_help.go",
  "cli/cmd/task_operations.go",
  "cli/cmd/task_operations_test.go",
  // Phase 3（G-LJ）一并删掉：它文档化的 -task-templates / -task-create 等 CLI 在上游编排体系
  // 删除后已不存在，留着只会让 agent 照着不存在的命令操作，并继续宣传模板选择。
  "cli/cmd/orchestration_help.md",
  "server/internal/api/http_task_groups.go",
  "server/internal/api/http_task_orchestration.go",
  "server/internal/api/http_task_orchestration_test.go",
  "server/internal/api/task_group_runner.go",
  "server/internal/kanban/group_messages_test.go",
  "server/internal/kanban/group_reopen_test.go",
  "server/internal/kanban/groups.go",
  "server/internal/kanban/groups_test.go",
  "server/internal/kanban/orchestration.go",
  "server/internal/kanban/orchestration_execution.go",
  "server/internal/kanban/orchestration_store.go",
  "server/internal/kanban/orchestration_test.go",
  "server/internal/kanban/plan.go",
  "server/internal/kanban/recovery.go",
  "server/internal/kanban/session_cleanup.go",
  "server/internal/kanban/session_cleanup_test.go",
  "server/internal/kanban/task_messages.go",
  "server/internal/kanban/task_messages_test.go",
  "server/internal/kanban/task_pagination_test.go",
  "web/src/components/TaskGroupPanel.tsx",
];

// 2) relay 隧道 + e2ee + tokenStation（G-H）：用户 2026-10-08 明确要求**彻底删除**，
//    不是「关掉开关」—— 包、路由、前端入口、proof 头一起没了。
//    这些路径在上游全都还在，合上游时最容易被整份带回来。
const REMOVED_RELAY_E2EE = [
  // 前端入口与服务
  "web/src/components/RelayLocalServicesDialog.tsx",
  "web/src/components/SessionQuickActions.tsx",
  "web/src/services/relayServices.ts",
  "web/src/services/tokenStation.ts",
  "web/src/services/e2ee.ts",
  // 后端包：relay 远程隧道
  "server/internal/relay/credentials.go",
  "server/internal/relay/device.go",
  "server/internal/relay/manager.go",
  "server/internal/relay/service.go",
  "server/internal/relay/service_test.go",
  "server/internal/relay/services.go",
  "server/internal/relay/tips.go",
  "server/internal/relay/wsconn.go",
  // 后端包：端到端加密
  "server/internal/e2ee/config.go",
  "server/internal/e2ee/crypto.go",
  "server/internal/e2ee/manager.go",
  "server/internal/e2ee/manager_test.go",
  // 后端路由
  "server/internal/api/http_relay_services.go",
  "server/internal/api/http_token_station.go",
];

const REMOVED = [...REMOVED_ORCHESTRATION, ...REMOVED_RELAY_E2EE];

for (const rel of REMOVED) {
  assert.ok(!fs.existsSync(path.join(root, rel)), `被删除的上游文件复活了：${rel}`);
}

// 悬空引用：只认 import/require 的模块路径，避免误伤无关同名字段
// （如 agent/config.go 的 tokenStationURL 是 relay 的独立配置，不是被删模块）
const DANGLING = /\b(?:from|require\()\s*["'][^"']*(relayServices|tokenStation|TaskGroupPanel|RelayLocalServicesDialog|SessionQuickActions|internal\/relay|internal\/e2ee|net\/e2ee|services\/e2ee)["']/;

function walk(dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (e.name === "node_modules" || e.name === "dist" || e.name.startsWith(".")) continue;
    const p = path.join(dir, e.name);
    if (e.isDirectory()) walk(p, out);
    else if (/\.(ts|tsx|js|jsx|mjs|go)$/.test(e.name)) out.push(p);
  }
  return out;
}

for (const p of [...walk(path.join(root, "web/src")), ...walk(path.join(root, "server")), ...walk(path.join(root, "cli"))]) {
  const hit = DANGLING.exec(fs.readFileSync(p, "utf8"));
  assert.ok(!hit, `${path.relative(root, p)} 仍引用已删模块 ${hit?.[1]}`);
}

// 3) 替代实现必须在位，被替换的模型必须真的不在了。
// 上游编排体系先被「任务自带流水」替代，2026-11 又整体换成「一条对话流 + router」——
// 所以这里反过来钉两件事：阶段类型不得复活，会话模型必须还在。
const kanbanTypes = fs.readFileSync(path.join(root, "server/internal/kanban/types.go"), "utf8");
assert.ok(!/type StageTemplate struct|Stages\s+\[\]StageTemplate|current_stage_index/.test(kanbanTypes), "阶段模型不得复活");
assert.ok(/type TaskActivity struct/.test(kanbanTypes), "会话式任务的 activity 模型丢失");

// 新建任务只接收一条消息；阶段流水载荷不得回到请求里。
const createTaskInput = fs.readFileSync(path.join(root, "server/internal/kanban/service.go"), "utf8");
assert.ok(/type CreateTaskInput struct \{[\s\S]*?\n\s*Input\s+string/.test(createTaskInput), "CreateTaskInput 必须接收用户留言");
assert.ok(!/type CreateTaskInput struct \{[\s\S]*?Stages\s/.test(createTaskInput), "CreateTaskInput 不得再接收阶段流水");

const worktreeFinish = fs.readFileSync(path.join(root, "server/internal/kanban/worktree_finish.go"), "utf8");
assert.ok(worktreeFinish.includes("FinishTaskWorktree"), "worktree 收尾（替代上游 recovery/session_cleanup）丢失");

// 上游的 task_groups REST 路由不得被重新注册
const httpSrc = fs.readFileSync(path.join(root, "server/internal/api/http.go"), "utf8");
for (const gone of ["/api/task-groups", "handleTaskGroups", "TaskOrchestration"]) {
  assert.ok(!httpSrc.includes(gone), `http.go 重新挂上了已删的编排端点：${gone}`);
}

// relay / e2ee 的路由与 proof 接线不得被重新注册（G-H，2026-10-08 彻底删除）。
// `protectedEndpoint` 也在名单里：它是上游那层鉴权中间件，G-I 把它整层删了 ——
// 它一旦回来，所有 `r.Get(..., h.protectedEndpoint(...))` 形式的接线会跟着回来。
for (const gone of ["/api/relay", "/api/e2ee", "e2eeHeaderName", "requireWSProof", "protectedEndpoint"]) {
  assert.ok(!httpSrc.includes(gone), `http.go 重新挂上了已删的 relay/e2ee 接线：${gone}`);
}

// 控制面前缀表里不得再出现 relay/e2ee：worker 上它们永远不会有 handler，
// 留着只是两条死路径（写进表里就等于声称「worker 不提供这两个能力」，
// 而真相是「谁都不提供」）。
const roleSrc = fs.readFileSync(path.join(root, "server/internal/nodeinfo/role.go"), "utf8");
for (const gone of ['"/api/relay"', '"/api/e2ee"']) {
  assert.ok(!roleSrc.includes(gone), `nodeinfo 控制面前缀表重新收回了已删端点：${gone}`);
}

// 上游 relay 域名依赖也必须断掉（G-H，2026-10-09 用户拍板「一起砍掉」）：
// 更新检查与下载曾硬编码 relay.a9gent.com —— 隧道删了、这条对上游服务器的外连还在，
// 等于删除只做了一半。缺省必须是「没有这个地址」，只能由构建期环境变量显式提供；
// 两台机器上真正被用到的只有这个字面量，故按整份源码扫（注释里也不许出现）。
for (const [file, why] of [
  ["web/src/services/appUpdate.ts", "又内置了 relay 版本检查地址"],
  ["server/internal/update/service.go", "又内置了 relay 下载回退"],
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  assert.ok(!src.includes("relay.a9gent.com"), `${file} ${why}`);
}

// 死键：入口删了、文案还在。用户能在 i18n 文件里看到「公网访问本地服务」这种
// 早已不存在的功能名，是「删了一半」最典型的残留。
for (const locale of ["zh-CN", "en-US"]) {
  const localeSrc = fs.readFileSync(path.join(root, `web/src/i18n/locales/${locale}.ts`), "utf8");
  assert.ok(
    !localeSrc.includes("fileTree.relayLocalServices"),
    `${locale}.ts 还留着已删入口的死键 fileTree.relayLocalServices`,
  );
}

// 文档残留（G-H，2026-10-17）：包、路由、前端入口都删了，但**描述当前状态**的文档里
// 还留着它们的位置 —— 架构文档列一个不存在的包、规则文档把已删服务当共享实例举例，
// 排查者会据此以为能力仍在。与上面的 i18n 死键是同一类「删了一半」。
// **只扫描述当前状态的文档**：docs/plans/ 与 docs/*-prd.md 是历史记录，它们提到 relay 是正确的。
// （README 曾经「与 upstream/main 逐字节相同」—— 2026-11-07 起改成本 fork 自己的说明，
//  上游门面由下面的条目检测钉住不许回来。）
// fork 自 G-TI 起有 controller/worker relay 隧道，不能再把 relay 一词当删除信号。
// 多节点文档只需禁上游公网 relay 残留；其余文档沿用原全禁正则。
for (const file of [
  "AGENTS.md",
  "docs/multi-node-control-plane.md",
  "docs/agent/rules/backend/directory.md",
  "docs/agent/rules/backend/layering.md",
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  const pattern = file === "docs/multi-node-control-plane.md"
    ? /\be2ee\b|token-station|relay\.a9gent\.com|公网访问本地服务/i
    : /\brelay\b|\be2ee\b|token-station/i;
  const hit = pattern.exec(src);
  assert.ok(!hit, `${file} 又把已删的 relay/e2ee 当成现存能力：${hit?.[0]}`);
}

// README 与 config.json（G-H，2026-10-17）：用户第一眼看到的就是它们 —— README 的
// 「访问模式」还列着 Relay 远程模式与端到端加密、启动参数表还写着 `-no-relayer`/`-e2ee`，
// config.json 模板里还留着这两个没人读的键。这里只做**精确字符串**检测：
// README 顶部的「官网」链接指向 relay.a9gent.com（上游项目站点，不是对本构建能力的声称），
// 所以不能对整份 README 扫 `relay` 这个词。
for (const [file, gone] of [
  ["README.md", "Relay remote mode"],
  ["README.md", "End-to-end encryption"],
  ["README.md", "Remote Access to Local Services"],
  ["README.md", "-no-relayer"],
  ["README.md", "-e2ee"],
  ["README.zh.md", "Relay 远程模式"],
  ["README.zh.md", "端到端加密"],
  ["README.zh.md", "远程访问本地服务"],
  ["README.zh.md", "通过 relayer远程访问"],
  ["README.zh.md", "-no-relayer"],
  ["README.zh.md", "-e2ee"],
  ["config.json", "no-relayer"],
  ["config.json", "e2ee"],
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  assert.ok(!src.includes(gone), `${file} 又写上了已删能力的说明：${gone}`);
}

// README 的上游门面（2026-11-07 用户拍板：把上游 agent9 的痕迹抹掉）：官网、Discord、Twitter、
// 微信群二维码、竞品对比报告、友情链接，以及「登录 a9gent.com 完成绑定」那段。
// 它们描述的是上游项目的社群与远程服务，不是本构建能做的事 —— 留着等于替上游拉人。
for (const [file, gone] of [
  ["README.md", "relay.a9gent.com"],
  ["README.md", "a9gent.com"],
  ["README.md", "Official Site"],
  ["README.md", "Discord"],
  ["README.md", "wechat-group"],
  ["README.md", "Competitive Analysis"],
  ["README.md", "Friend Links"],
  ["README.md", "Enable Remote Access"],
  ["README.zh.md", "relay.a9gent.com"],
  ["README.zh.md", "官网"],
  ["README.zh.md", "Discord"],
  ["README.zh.md", "微信群"],
  ["README.zh.md", "竞品对比"],
  ["README.zh.md", "友情链接"],
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  assert.ok(!src.includes(gone), `${file} 又把上游社群/远程服务当本项目的入口：${gone}`);
}

// 上游社群资产与竞品对比文档（已删）不许复活。
for (const rel of [
  "docs/remote-vibe-project-comparison.md",
  "docs/remote-vibe-project-comparison.pdf",
  "docs/images/mindfs-wechat-group.webp",
]) {
  assert.ok(!fs.existsSync(path.join(root, rel)), `已删的上游营销文件复活了：${rel}`);
}

// relay 时代的「资源别名前缀」也一并清掉（G-H，2026-10-09）：服务端的
// RelayAssetsAlias()、前端的 RELAY_ASSETS_PREFIX、SW 里注入的 RELAY_ALIAS，
// 都只为「relay 会把相对 bundle 改写成 /<前缀>-assets/」这一种形态存在。
// 产生者（服务端 relayed 改写、relay 的 /n/<token>/ 路径）已删，产物里恒为
// <部署前缀>/assets/。**留一半比全留更糟**：两边不一致时排查者会以为别名仍受支持。
for (const [file, gone] of [
  ["internal/deploy/prefix.go", "RelayAssetsAlias"],
  ["server/internal/api/prefix.go", "RelayAssetsAlias"],
  ["web/src/services/net/prefix.ts", "RELAY_ASSETS_PREFIX"],
  ["web/src/main.tsx", "RELAY_ASSETS_PREFIX"],
  ["web/vite.config.ts", "RELAY_ALIAS"],
  // 同一个别名机制的第三块：index.html 里那段「主包加载失败就 alert 版本太老」的兜底。
  // 它的 showNotice() 只在 relay 节点页（/n/<token>/）才放行，而产生这种 URL 的 relay
  // 已经不存在 —— 兜底 100% 触发不了，配合构建期注入的主包正则一起删掉。
  // （本地真出现旧缓存/资源缺失由 services/platform/staleAssetRecovery.ts 收口。）
  ["web/index.html", "MINDFS_MAIN_ASSET_RE"],
  ["web/index.html", "isRelayNodePage"],
  ["web/vite.config.ts", "MINDFS_MAIN_ASSET_RE"],
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  assert.ok(!src.includes(gone), `${file} 又出现了 relay 资源别名接线：${gone}`);
}

// 鸿蒙（HarmonyOS ArkTS）原生壳：整个 harmony/ 目录连同构建接线与前端平台身份一起删掉
// （2026-11-07 用户拍板「只留自己做的壳」）。它是上游建的壳，上游那份还在 upstream/main，
// 合上游时会被整份带回来 —— 而且带回来后在文件级 diff 里只是"没差异了"。
// 目录级检测比内容级更可靠：harmony/ 下出现任何文件就红，不用管它里面写了什么
// （原来那两条文本检测钉的 relay 判定与 MindFSLauncherNodeSync 桥，一并被目录级覆盖）。
assert.ok(!fs.existsSync(path.join(root, "harmony")), "上游的鸿蒙壳复活了：harmony/");

const makefile = fs.readFileSync(path.join(root, "Makefile"), "utf8");
// 只钉**接线**（目标定义与变量赋值），不钉注释里提到它的说明文字 —— 注释是留给合上游的人看的。
const harmonyWiring = /^\s*(?:build-harmony\s*:|(?:HARMONY|DEVECO)_[A-Z_]+\s*\?=)/m;
assert.ok(
  !harmonyWiring.test(makefile),
  "Makefile 又接回了鸿蒙壳构建（build-harmony 目标或 HARMONY_*/DEVECO_* 变量）",
);

const webPackage = JSON.parse(fs.readFileSync(path.join(root, "web/package.json"), "utf8"));
assert.ok(!("build:harmony" in (webPackage.scripts || {})), "web/package.json 又加回了 build:harmony");

// 平台身份只承认自己有的壳：android / ios / native（web 是浏览器）。
const runtimeSrc = fs.readFileSync(path.join(root, "web/src/services/platform/runtime.ts"), "utf8");
assert.ok(!/type NativePlatform =[^;]*harmony[^;]*;/.test(runtimeSrc), "NativePlatform 又承认 harmony 平台");
const bridgeSrc = fs.readFileSync(path.join(root, "web/src/services/platform/nativeBridge.ts"), "utf8");
assert.ok(
  !/(?:MindFSHarmony\s*\?:|\bwin\.MindFSHarmony|window\.MindFSHarmony)/.test(bridgeSrc),
  "nativeBridge 又去探测鸿蒙壳的桥对象 MindFSHarmony",
);
for (const p of walk(path.join(root, "web/src"))) {
  const src = fs.readFileSync(p, "utf8");
  assert.ok(!/isHarmonyRuntime|VITE_NATIVE_PLATFORM=harmony/.test(src), `${path.relative(root, p)} 又接回 harmony 分支`);
}

// relay 留在原生壳里的最后一块：MindFSLauncherNodeSync 的 JS 接口与 storeRelayNodes/consumeRelayNodes。
// 它的唯一调用方是鸿蒙壳的注入脚本，鸿蒙删了它就没有人调；安卓壳的节点同步走 Capacitor 插件
// （LauncherNodeSync.getLauncherNodes / setLauncherNodes），跟 relay 无关。
for (const [file, gone] of [
  ["web/android/app/src/main/java/com/mindfs/app/MainActivity.java", "MindFSLauncherNodeSync"],
  ["web/android/app/src/main/java/com/mindfs/app/MainActivity.java", "storeRelayNodes"],
  ["web/android/app/src/main/java/com/mindfs/app/LauncherNodeSyncPlugin.java", "relay"],
]) {
  const src = fs.readFileSync(path.join(root, file), "utf8");
  assert.ok(!src.includes(gone), `${file} 又把 relay 节点同步接回了安卓壳：${gone}`);
}

console.log(`✓ 上游裁剪面完整：${REMOVED.length} 个被删文件未复活、无悬空引用、替代实现在位`);
});
