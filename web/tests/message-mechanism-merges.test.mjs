// 「该合并 / 该砍掉」的**删除契约测试** —— 每条对应 `docs/archive/analysis/message-mechanisms.md` §3.2 / §3.4 的一项。
//
// 层次说明（别把这一层当行为测试）：本文件全部是**源码结构断言**，钉的是「重复机制已经不存在」，
// 不是「行为正确」。它的价值只有两个：
//   ① 让「该砍什么」变成可判定的 —— 每条现在**红**，砍完才绿；
//   ② 防止砍掉之后被人「顺手加回来」。
// 所以每条都配一句「为什么这算重复」的依据。能写成行为测试的一律写在
// `session-core-unit.test.mjs` 或 `session-overlay-unit.test.mjs` 里，本文件不替代它们。
//
// 凡是能**自动推导**的判据（死帧、重复点计数）就不硬编码清单 —— 硬编码的清单会随着代码
// 演化变成谎话，而推导出来的不会。
import assert from "node:assert/strict";
import { test } from "vitest";
// 两类读法分工明确（source-map.mjs 的 MODULES 会把逻辑路径读成「拼接视图」）：
//   · readLogicalSource —— 按逻辑路径读拼接视图，给 App.tsx 这类已被拆散的模块用
//     （`clearLocalPendingForSession` 现在住在 app/useSessionPending.ts，逻辑路径才找得到）；
//   · readFileSync —— 未经 patch 的物理读，给「全仓只允许一个文件实现」这类断言用
//     （拼接视图会把 src/services/session.ts 登记的兄弟模块内容再读一遍 → 同一处命中两次）。
import { readdirSync, statSync } from "./source-map-fs.mjs";
import { readSource as readLogicalSource, rawReadFileSync as readFileSync } from "./source-map.mjs";
import { execSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import path from "node:path";

const webRoot = path.resolve(fileURLToPath(new URL("..", import.meta.url)));
const repoRoot = path.resolve(webRoot, "..");
const srcRoot = path.join(webRoot, "src");

/** 递归收集 web/src 下所有源文件。 */
function walk(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const full = path.join(dir, name);
    if (statSync(full).isDirectory()) out.push(...walk(full));
    else if (/\.(ts|tsx)$/.test(name)) out.push(full);
  }
  return out;
}
const srcFiles = walk(srcRoot);
/**
 * 扫源码找标识符。**先剥注释** —— 否则「某个被废除的写法不得回潮」这类断言会被
 * 解释它的注释自己触发（这些测试的红/绿因此变成谎话）。踩过两次：`inferredSeq`、
 * `forceNoTruncate`。剥注释后，注释里自由地写「曾经用 X，为什么删掉」不会干扰判据。
 */
// **行数保持不变**：块注释整体替换成等量换行、行注释只删内容。
// 否则 where() 报的行号是「剥注释后的偏移」，会把人指到错误的位置（实测踩过）。
const stripComments = (src) =>
  src
    .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, ""))
    .replace(/\/\/[^\n]*/g, "");
/** @returns {Array<{file:string,line:number,text:string}>} */
function scanSrc(re) {
  const hits = [];
  for (const file of srcFiles) {
    stripComments(readFileSync(file, "utf8")).split("\n").forEach((text, i) => {
      if (re.test(text)) hits.push({ file: path.relative(webRoot, file), line: i + 1, text: text.trim() });
    });
  }
  return hits;
}
/**
 * 交换行合并/持久化的实现所在（2026-10-07 从 services/session.ts 抽出）。
 * 这几条守卫钉的是「这段逻辑长什么样」，所以跟着实现走，不认死文件路径 ——
 * 只要它还在这一簇里就有效。
 */
const mergeSrc = () =>
  readFileSync(path.join(srcRoot, "services/session/sessionExchangeMerge.ts"), "utf8");
const countOf = (re) => scanSrc(re).length;
const where = (hits, n = 4) =>
  hits.slice(0, n).map((h) => `${h.file}:${h.line}`).join(" · ");

// ─────────────────────────────────────────────────────────────────────────────
// ② 「瞬时 vs 持久」必须**只有一处实现**，且两条路径都走它
// 依据：冲突①②。`dropTransientExchanges` 用谓词、`mergeSessionExchanges` 内联 `seq > 0`，
// 于是「同一行该不该留」有两把尺，去留取决于先跑哪条路径。
//
// 原判据写成「谓词本身该消失（类别由数据结构表达）」—— 那是**两泳道**的架构目标，不是
// 当前这一步能安全交付的（需要把瞬时时序从行数组里搬出来，牵动乐观回声 / ask 卡 / 队列续轮 /
// 子会话 / 双挂载五处边界）。**能真正防止 bug 回归**的不变量是这个：
// 判定只有一处实现，且两条对外路径都调用它 —— 只要有人再内联一次，这条就红。
// 两泳道仍记在 `docs/archive/analysis/message-mechanisms.md` §3.2 ② 作为目标形态。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·②】瞬时/持久的判定只能有一处实现，两条路径都必须走它", () => {
  const file = mergeSrc();
  // ① 谓词存在且被两条路径调用
  const mergeStart = file.indexOf("export function mergeSessionExchanges(");
  const composeStart = file.indexOf("export function composeLoadedExchanges(");
  assert.ok(mergeStart >= 0 && composeStart >= 0, "找不到两个组装函数");
  const mergeBody = file.slice(mergeStart, composeStart);
  const composeEnd = file.indexOf("export function isTransientExchange(");
  const composeBody = file.slice(composeStart, composeEnd > 0 ? composeEnd : composeStart + 3000);
  assert.match(mergeBody, /isTransientExchange\(/, "mergeSessionExchanges 必须走共用谓词，不得内联 seq 判定");
  assert.match(composeBody, /isTransientExchange\(/, "composeLoadedExchanges 必须走共用谓词");

  // ② 交换行域内不得再出现内联的「是否持久行」判定
  //
  // 判据从「排除 services/session.ts 一个文件」改成「**全仓只允许一个文件实现这把尺**」
  // （2026-10-07）。原写法隐含「尺必须住在 session.ts」，那是对文件布局的断言而不是对
  // 架构的断言：这簇纯函数已经拆到 sessionExchangeMerge.ts，于是它既漏掉了真正的第二把
  // 尺（新文件里内联），又逼着每次搬代码都得回来改白名单。换成「恰好一个文件」后强度
  // 反而更高：谁在哪都行，出现第二个文件就红。
  const RULER = /seq \|\| 0\) *[><]=? *0|seq \|\| 0\) !== 0/;
  const inline = scanSrc(RULER);
  const rulers = [...new Set(inline.map((h) => h.file))];
  assert.equal(
    rulers.length,
    1,
    `「是不是持久行」这把尺只能有一个实现文件。今天有 ${rulers.length} 个：${rulers.join(" · ")}（${where(inline)}）`,
  );
  assert.equal(
    rulers[0],
    "src/services/session/sessionExchangeMerge.ts",
    `这把尺的归属文件变了（现在是 ${rulers[0]}）。它必须与 isTransientExchange 同文件 —— 判据和实现分家就会各自漂移。`,
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ③ 工具卡去重只能有一处
// 依据：冲突③ —— `windowToolCallIds`（渲染前让位）与 `dedupeToolCards`（时间线内保留首个）
// 是同一个 concern 的两套判据（callId 集合 vs 首个保留）。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·③】工具卡去重不得有两套判据（windowToolCallIds 应消失）", () => {
  const hits = scanSrc(/windowToolCallIds/);
  assert.equal(hits.length, 0, `工具卡去重两处实现（见 §3.4 冲突③）。今天仍在：${where(hits)}`);
});

// ─────────────────────────────────────────────────────────────────────────────
// ④ 瞬时 overlay 的身份对账不得退回正文相似猜测。
// 同一轮的实时项与落盘项用 MindFS 身份关联；相同正文可以合法地出现在不同轮次。
test("【红·④】overlay 只按角色类别和 mindfs_id 对账", () => {
  const overlayPath = path.join(srcRoot, "shared", "sessionOverlay.ts");
  const overlay = stripComments(readFileSync(overlayPath, "utf8"));
  const cache = stripComments(
    readFileSync(path.join(srcRoot, "app", "useSessionStreamCache.ts"), "utf8"),
  );
  const realtime = stripComments(readLogicalSource("src/app/useRealtimeEvents.ts"));
  const sessionService = stripComments(
    readFileSync(path.join(srcRoot, "shared", "sessionTypes.ts"), "utf8"),
  );
  assert.match(overlay, /mindfs_id/);
  assert.match(overlay, /roleCategory/);
  assert.match(overlay, /renderedIdentities/);
  assert.match(cache, /mindfs_id/);
  assert.match(realtime, /event\.mindfs_id/);
  assert.match(sessionService, /mindfs_id\?: string;/);
  assert.doesNotMatch(
    overlay,
    /normalizeOverlayText|windowUserCounts|turnPersistedTexts|contentOf|\.includes\(/,
    "overlay must not guess identity from message text",
  );
});

// ⑤ 「这个会话在不在回复」只能有一个真值源
// 依据：冲突⑤ —— 曾经是 9 个机制、五处存储（cache/drawer/selected/pendingBySessionRef/
// multiProjectPendingRef）。2026-10-07 已彻底收敛：pending **纯派生**，唯一真相是
// `multiProjectPendingByKey`（见 pending-single-source.test.mjs）。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑤】清除 pending 必须覆盖「唯一真相 + 各处乐观行」（残缺清除 = 状态漂移）", () => {
  // 2026-10-06 收窄、2026-10-07 重写。原文说「五处存储都是投影，清除必须覆盖五处」——
  // 那个前提已经反了：会话对象上**不再存 pending**（写它 = 又长出一份会卡死的状态），
  // 现在只剩两样东西要清：
  //   · **唯一真相** `multiProjectPendingByKey`（经 `setMultiProjectSessionPending`）；
  //   · 各处的 `pending_ack` **乐观行**（半透明的「正在回复」占位），散在缓存 / 抽屉 /
  //     选中 / 列表 / pendingBySessionRef 五处。
  // 漏掉唯一真相 = 灯不灭、输入框一直显示停止符号；漏掉某一处乐观行 = 那条占位永久
  // 停在半透明。所以清除仍必须是一次覆盖全部 —— 只是「全部」的含义从「五份 pending
  // 副本」变成了「一份真相 + 五处乐观行投影」。
  const file = readLogicalSource("src/App.tsx");
  const start = file.indexOf("const clearLocalPendingForSession = useCallback(");
  assert.ok(start >= 0, "找不到清除编排者 clearLocalPendingForSession");
  // 函数体到下一个顶层 useCallback 为止
  const nextTop = file.indexOf("\n  const ", start + 10);
  const body = file.slice(start, nextTop > 0 ? nextTop : start + 4000);
  for (const place of [
    "pendingBySessionRef",
    "sessionCacheRef",
    "setSelectedSession",
    "setDrawerSessionForRoot",
    "setMultiProjectSessionPending",
  ]) {
    assert.match(body, new RegExp(place), `清除编排者漏了「${place}」—— 那一处会永久停在 pending`);
  }
  // 唯一真相必须真的被清（少了这一句，灯就永久亮着 —— 这正是纯派生要根治的症状）。
  assert.match(
    body,
    /setMultiProjectSessionPending\(resolvedRoot, resolvedKey, false\)/,
    "清除编排者必须清唯一真相 multiProjectPendingByKey",
  );
  // 残缺清除的指纹：往会话对象上手写 `pending: true|false`（= 又长出一份不会被清的
  // 副本）。纯派生之后这种写法必须归零 —— 旧版这里查的是 `setSelectedPendingByKey`，
  // 那个函数已随本轮重构删除，改查更直接的字面量。
  const partial = scanSrc(/pending:\s*(true|false)\b/);
  assert.equal(
    partial.length,
    0,
    `存在往会话对象上手写 pending 的残缺清除（灯不灭的直接来源）。今天 ${partial.length} 处：${where(partial)}`,
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑥ 乐观回声的「确认」只能有一个判据
// 依据：冲突⑥ —— 同一条乐观行（`pending_ack`）被三种匹配键清：`content+timestamp`、
// `role+content`、全量清。**这条做成自动推导**：数「清 pending_ack 的位置」，
// 今天实测 7 处（按本判据计 —— 过滤掉了类型声明与 `=== true` 的读点）。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑥】乐观回声的两条判据各只能有一处实现", () => {
  // 依据：冲突⑥。原本这个形状散在 7 处：1 处创建、2 处**无条件清**（App.tsx 与
  // useRealtimeEvents 各写了一份完全一样的局部 `clearPendingAck`）、2 处**认领**
  // （按 content+timestamp 匹配并把 seq 转正）。
  //
  // 真重复的是后两个家族，各自收敛成一个导出函数：
  //   · 清空 → `services/session.ts` 的 `settlePendingAcks`
  //   · 认领 → 同文件的 `isSamePendingEcho`
  // 判据按**形状**数，不按 `pending_ack` 这个词数（读点与创建点本来就该保留）。
  const clearShape = scanSrc(/if \(exchange\?\.pending_ack !== true\) return exchange;/);
  assert.equal(
    clearShape.length,
    1,
    `「无条件清」只能有一处实现（在 settlePendingAcks 里）。今天 ${clearShape.length} 处：${where(clearShape)}`,
  );
  const claimShape = scanSrc(/pending_ack !== true\) return false;/);
  assert.equal(
    claimShape.length,
    1,
    `「认领谓词」只能有一处实现（在 isSamePendingEcho 里）。今天 ${claimShape.length} 处：${where(claimShape)}`,
  );
  const inlineClear = scanSrc(/pending_ack === true\s*\?/);
  assert.equal(
    inlineClear.length,
    0,
    `不得再内联「匹配后清空」的形状（要用共用函数）。今天 ${inlineClear.length} 处：${where(inlineClear)}`,
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑦ exchange_aux：两种语义**各自正确**，但拼接必须幂等
// 依据（2026-10-06 更正）：一度判定「统一成按 seq 覆盖」，核对调用方后确认**那是错的** ——
//   · `restoreActiveSession` 走覆盖：窗口回包是那些 seq 的**权威快照**；
//   · `appendExchangeAuxDelta` 走拼接：增量路径里同一个 seq 会**陆续追加**新的 thought/tool
//     项，覆盖会把先到的丢掉（它只有一个生产调用方：`session.ts` 的增量同步）。
// 真正的缺陷只是拼接**不幂等** —— 重投递（游标漂移、同步重跑、重锚定重复投递）会把同一张
// 工具卡再加一遍。所以这里钉的不是「删掉谁」，而是「各自守住自己的契约」。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑦】aux 拼接必须幂等，且窗口路径不得用它（覆盖语义）", () => {
  const file = mergeSrc();
  const start = file.indexOf("export function appendExchangeAuxDelta(");
  assert.ok(start >= 0, "找不到 appendExchangeAuxDelta");
  const body = file.slice(start, file.indexOf("\n}", start));
  assert.match(
    body,
    /const seen = new Set\(/,
    "拼接必须去重（幂等）：否则增量重投递会把同一张工具卡再加一遍",
  );
  // 窗口路径必须走覆盖：不得出现「用 append 打窗口回包」的写法
  const app = readFileSync(path.join(webRoot, "src/App.tsx"), "utf8");
  assert.doesNotMatch(
    app,
    /appendExchangeAuxDelta\(/,
    "窗口路径（restoreActiveSession）必须用按 seq 覆盖，不得用拼接",
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑧ 落盘淘汰只能有一个判据
// 依据：冲突⑧ —— `mergeSessionExchanges`「加载只增不减」与 `toPersistentSession`「写时从头部淘汰」
// 相反；而窗口态的 `forceNoTruncate` 又绕开上限，同一会话两种落盘体积。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑧】写盘淘汰不得有绕过上限的例外（forceNoTruncate 应消失）", () => {
  const hits = scanSrc(/forceNoTruncate/);
  assert.equal(hits.length, 0, `淘汰判据被绕过（见 §3.4 冲突⑧）。今天仍在：${where(hits)}`);
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑨ compact 边界规则必须删除
// 依据：冲突⑨ —— 该规则的**前提是假的**：注释称「compact 是服务端历史的重置点」，而服务端交换
// JSONL 是 append-only（全仓唯一 `os.Remove` 在两处 `DeleteSession`），compact 只写一条
// CompactNotice aux。行为层已另有一条红测试证明它会丢掉「本轮中途 compact 时的在途行」。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑨】composeLoadedExchanges 不得再按 compact 边界切瞬时行", () => {
  const file = mergeSrc();
  const start = file.indexOf("export function composeLoadedExchanges(");
  assert.ok(start >= 0, "找不到 composeLoadedExchanges");
  const body = file.slice(start, file.indexOf("\n}", start));
  assert.doesNotMatch(
    body,
    /lastCompact/,
    "compact 边界规则仍在，而它依据的前提（服务端会重置历史）是假的（见 §3.4 冲突⑨）",
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑨-c compact 时的客户端清理点：依据也是假的，且会误伤本轮
// 依据：`useRealtimeEvents` 的 `compact_notice` 分支注释写着「服务端历史整个重置了…
// 此刻没有在途回合，不存在误伤」—— **两句都不成立**：
//   · 服务端交换 JSONL 是 append-only（唯一 `os.Remove` 在两处 `DeleteSession`）；
//   · `compact_notice` 是**轮内**流事件（`handleSessionStream` 的一个 case），当时正有在途回合。
// 后果：compact 一到就把该会话所有 seq=0 行丢掉 —— 连同**本轮 compact 之前**那些还没落盘的
// 内容，以及刚追加的那条 compact 通知自己。
//
// 为什么用结构断言而不是行为测试：这个点在 hook 内部（`useRealtimeEvents`），不可 import。
// 删除它是对的：一轮结束 / reset 两处清理已覆盖陈旧行，加载时 `inFlight=false` 也是兜底。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑨c】compact 分支不得清瞬时行（它的依据为假，且会丢掉本轮前半段）", () => {
  // 判据只看 **compact 分支内部**：`useRealtimeEvents` 里另有一处 `dropTransientExchanges`
  // 是合法的（收尾时对「不会重锚定的会话」清尾巴），不能一起数进来 —— 那条是必要清理。
  const src = stripComments(readLogicalSource("src/app/useRealtimeEvents.ts"));
  const start = src.indexOf('case "compact_notice"');
  assert.ok(start >= 0, "找不到 compact_notice 分支");
  const next = src.indexOf("case ", start + 10);
  const body = src.slice(start, next > 0 ? next : undefined);
  assert.doesNotMatch(
    body,
    /dropTransientExchanges/,
    "compact 分支仍在清瞬时行：服务端历史并未重置（交换 JSONL append-only），" +
      "而 compact 是**轮内**事件 ⇒ 会把本轮 compact 之前还没落盘的内容一起丢掉",
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑫ 不得存在「发出但无人消费」的帧
// **自动推导**：从 `WSResponse{...}` 块里提取帧类型（今天 25 个），逐个查 web/src 是否引用。
// 今天 2 个是死的：session.answer_question.accepted、session.repointed。
// 注意别用「全仓 Type: 字面量」去提 —— 那会把 agent 事件类型（message_chunk 等）与
// Web Push 类型（session.ask_user）也算进来，产生 5 个假阳性。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑫】服务端发出的 WS 帧必须都有前端消费者", () => {
  const raw = execSync(
    'grep -rhA3 "WSResponse{" server/internal/api/ || true',
    { cwd: repoRoot, encoding: "utf8", shell: "/bin/bash" },
  );
  const types = new Set(
    [...raw.matchAll(/Type:\s*"([a-z_][a-z_.]*)"/g)].map((m) => m[1]),
  );
  assert.ok(types.size >= 20, `帧类型提取异常（只提到 ${types.size} 个）——判据本身坏了，别当成通过`);

  const consumed = new Set(
    srcFiles
      .map((f) => readFileSync(f, "utf8"))
      .join("\n")
      .match(/"([a-z_][a-z_.]*)"/g)
      ?.map((s) => s.slice(1, -1)) ?? [],
  );
  const dead = [...types].filter((t) => !consumed.has(t));
  assert.deepEqual(dead, [], `以下帧服务端会发、前端零引用（见 §3.4 冲突⑫）：${dead.join(", ")}`);
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑮ 四组「同一件事写两遍」各自收敛到一处
// **自动推导**：扫 web/src 数重复点，不硬编码位置。
// 今天的实测计数写在断言消息里，便于一眼看出收敛进度。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑮a】附件的文本 token 只能有一个组装点", () => {
  const hits = scanSrc(/`\[file: \$\{/);
  assert.ok(
    hits.length <= 1,
    `[file: ] 的组装写在了多处（改一处必漏其余）。今天 ${hits.length} 处：${where(hits)}`,
  );
});

test("【红·⑮b】plan 文本前缀只能有一个所有者（检测/剥离/拼装同源）", () => {
  const hits = scanSrc(/"\/plan|'\/plan/);
  assert.ok(
    hits.length <= 1,
    `同一个 /plan 前缀被多处各自解析/拼装（改格式必漏）。今天 ${hits.length} 处：${where(hits)}`,
  );
});

test("【红·⑮c】selection 的去重必须**按会话**且**按完整 selection** 判等", () => {
  // 2026-10-06 更正：原先判成「`contextCache` 与 `buildClientContext` 是同一判定的两处实现」，
  // 核对后**不成立** —— 两者是不同操作：`buildClientContext` 是**构建**（camel→snake），
  // `compactContext` 是**去重**（同一个 selection 不每条消息都重复带，省字节）。
  // 服务端 `buildUserPrompt` 只用**当前这条**消息的 selection，所以去重是刻意的设计，不是补丁。
  //
  // 该钉的是它的**边界**（这两条错了就会丢上下文或误判相等）：
  // selection 去重已搬到 sessionContext.ts（2026-10-07）；守卫跟着实现走。
  const file = readFileSync(path.join(srcRoot, "services/session/sessionContext.ts"), "utf8");
  assert.match(
    file,
    /if \(sessionKey\) \{\s*\n\s*const prev = contextCache\.get\(sessionKey\);/,
    "去重必须**按会话**：跨会话共用一条缓存会让新会话的第一条消息就丢掉 selection",
  );
  assert.match(
    file,
    /return `\$\{filePath\}:\$\{startLine\}:\$\{endLine\}:\$\{text\}`;/,
    "判等键必须包含 file+行号+文本；漏任一项会把「同一个文件的不同选区」误判成没变",
  );
});

test("【红·⑮d】context_window 归常驻状态条：exchange 优先，会话级只兜底", () => {
  // 2026-11-28 更正：上下文/用量不再挂进逐轮 TurnMeta（那会拆散轮次身份、画出两条
  // 控件行，也逼着每轮页脚重复展示同一份会话状态）。现在归底部常驻状态条：
  //   · 最新一条有 `context_window` 的 exchange（每轮真值 / message_done 回填）；
  //   · 都没有时才用会话级 `context_window` 兜底。
  // 控件行只保留复制 / fork / 完成时间，不含统计。
  const blocksFile = readFileSync(path.join(srcRoot, "hooks/sessionBlocks.ts"), "utf8");
  const fallbackFile = readFileSync(path.join(srcRoot, "hooks/sessionTimeline.ts"), "utf8");
  const statusFile = readFileSync(path.join(srcRoot, "shared/sessionStatus.ts"), "utf8");
  assert.doesNotMatch(
    blocksFile,
    /contextWindow: ex\.context_window,/,
    "逐轮 TurnMeta 不再承载统计（否则又会长出每轮重复的统计行）",
  );
  assert.doesNotMatch(
    fallbackFile,
    /applySessionContextWindow/,
    "会话级窗口补丁已删除：它只改最后一个条目的 meta，拆散了整轮身份",
  );
  assert.match(
    statusFile,
    /!contextWindow && validContextWindow\(exchange\.context_window\)/,
    "exchange 的窗口必须优先进入状态条",
  );
  assert.match(
    statusFile,
    /contextWindow: contextWindow \|\| sessionContextWindow/,
    "会话级窗口只在前者缺失时兜底",
  );
});

// ─────────────────────────────────────────────────────────────────────────────
// ⑬ 无界缓冲必须加上限
// 依据：冲突⑬ —— `pendingStreams`（无 handler 时缓存事件，只 push 不设阈值）与
// `ReplyingList`（仅 userShell 有 256KB 截断）都没有真正的容量上限。
// ─────────────────────────────────────────────────────────────────────────────
test("【红·⑬】pendingStreams 必须有上限，且 push 路径要**用上**它", () => {
  // pendingStreams 与它的容量上限住在派发层，2026-10-08 随订阅登记搬进 sessionDispatcher.ts。
  const file = readFileSync(path.join(srcRoot, "services/session/sessionDispatcher.ts"), "utf8");
  // 判据分两段：常量存在 **且** push 处真的按它裁剪 —— 只看常量会被「定义了没用」骗过。
  assert.match(
    file,
    /const PENDING_STREAM_LIMIT = \d+;/,
    "缺少容量上限常量：长回合 + 无人订阅会无声堆积（见 §3.4 冲突⑬）",
  );
  const pushStart = file.indexOf("const queued = this.pendingStreams.get(sessionKey)");
  assert.ok(pushStart >= 0, "找不到 pendingStreams 的 push 路径");
  const pushBody = file.slice(pushStart, pushStart + 600);
  assert.match(
    pushBody,
    /PENDING_STREAM_LIMIT/,
    "push 路径没有按上限裁剪（只定义常量不算修）",
  );
});
