import assert from "node:assert/strict";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { test } from "vitest";

test("node-manager-panel", async () => {
const root = path.resolve(import.meta.dirname, "..");
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

const panel = read("src/components/NodeManagerPanel.tsx");
const api = read("src/services/api.ts");
// 会话 HTTP 调用已搬到 sessionApi.ts（2026-10-07）；守卫跟着实现走。
const session = read("src/services/sessionApi.ts");
const app = read("src/App.tsx");

// ——— 跨节点抓取：失败必须抛出并给出重试，不能静默吞成 [] ———
// 背景：某个节点偶发拉不到时，原来 catch→[] 会让它整块从项目列表/文件树里凭空消失，
// 且重拉只在 WS 重连或用户操作时发生，没人重试 → 长时间不恢复、也无从知道原因。
assert.match(
  session,
  /console\.error\("\[Session\] Failed to fetch multi-root sessions:", err\);[\s\S]{0,300}?throw err;/,
  "fetchMultiRootSessions 必须把失败抛出，不得吞成 []",
);

assert.match(api, /export async function withNodeRetry<T>\(run: \(\) => Promise<T>\): Promise<T>/, "必须提供 withNodeRetry");
assert.match(api, /err instanceof APIError\s*\?\s*err\.status >= 500\s*:/, "只有 5xx 才重试；4xx 是明确回错，重试无意义");
assert.match(api, /NODE_RETRY_DELAYS_MS/, "重试之间必须有退避间隔");

assert.match(
  app,
  /withNodeRetry\(\(\) => protectedJSON<ManagedRootPayload\[\]>\(appPath\("\/api\/dirs", node\.id\)\)\)/,
  "逐节点 dirs 抓取必须走 withNodeRetry",
);
assert.match(app, /reportError\("node\.load_failed"/, "节点加载失败必须发可见提示");
assert.match(
  app,
  /retryAction: async \(\) => \{[\s\S]{0,240}?await refreshManagedRoots\(\);/,
  "节点加载失败的提示必须带可用的重试动作",
);

// ——— 面板：编辑交互 ———
// 曾经做成「点行内文本即进入编辑」，实测容易误触，改为只认「编辑」按钮。
assert.match(panel, /onClick=\{\(\) => startEdit\(node\)\}/, "「编辑」按钮必须能进入编辑态");
assert.doesNotMatch(
  panel,
  /onClick=\{editing \? undefined : \(\) => startEdit\(node\)\}/,
  "点行内文本不得进入编辑态（易误触），只能点「编辑」按钮",
);

// ——— 面板：local 的特殊处理 ———
assert.match(panel, /disabled=\{isSelf\}/, "本机的地址框必须不可输入");
assert.match(
  panel,
  /isSelf \? \{ name, color: draftColor \} : \{ name, color: draftColor, url: nextUrl \}/,
  "local 的 url 不得提交：读取时会被 deviceLocalNodeURL() 覆盖，提交了也是白提交",
);
assert.match(panel, /\{!isSelf \? \(/, "本机不得有删除入口");

// ——— 面板：改地址的校验 ———
// 直连地址完全自由输入：只做语法归一与「同 origin+前缀」去重，不再要求保存前探活。
// 人手写的地址常常只是这台机器的某个入口，探活失败不该阻止保存；在线状态由刷新后的探针给出。
assert.doesNotMatch(
  panel,
  /probeCandidateUrl/,
  "改地址不得再要求保存前探测连通性：直连地址允许自由输入",
);
assert.match(
  panel,
  /const nextKey = nodeBaseKey\(nextUrl\);\s*const clash = getNodes\(\)\.some\(/,
  "改地址必须先按归一后的 origin+前缀判断是否与其它节点重复",
);
assert.match(
  panel,
  /if \(clash\) \{\s*setError\(t\("nodeManager\.urlExists"\)\);/,
  "改地址必须拦截与其它节点同「origin + 前缀」：读取时的去重键是这两个加起来，同 origin 不同前缀是两个合法节点（同一台机器挂两个前缀），不能拦",
);

// 冲突判断必须用路径感知的去重键（nodeRegistry.nodeBaseKey）：两处口径不同就会拦掉
// 同一台机器上合法的两个前缀（实测 PC 上 WSL 走 /mindfs、Windows worker 走 /mindfs-win）。
// 对方的地址按 url || relayUrl 解析：relay-only 节点也有可用基址，只比 url 会漏拦。
assert.match(
  panel,
  /const clash = getNodes\(\)\.some\(\s*\(n\) => n\.id !== node\.id && nextKey !== "" && nodeBaseKey\(nodeRouteBase\(n\)\) === nextKey,?\s*\)/,
  "改地址的冲突判断必须用路径感知的去重键",
);

// ——— 直连可选、relay 兜底 ———
// 未配直连的边控端只有 relayUrl：编辑时留空 = 继续走 relay，但清空后必须还有可用基址。
assert.match(
  panel,
  /const rawDraft = String\(draftUrl \|\| ""\)\.trim\(\);\s*if \(!rawDraft && !node\.relayUrl\) \{\s*setError\(t\("nodeManager\.urlInvalid"\)\);/,
  "清空直连后必须还有 relay 兜底，否则这个节点就没有地址了",
);

// ——— 角色判定：只在真的拿到 role 时下判断 ———
// 原来探不到也走 else 把标记抹掉，于是一次瞬时超时/离线就把「运行节点」打回「在线」。
assert.match(
  panel,
  /const role = String\(info\?\.role \|\| ""\)\.trim\(\);\s*if \(!role\) return;/,
  "role 探测失败必须保留上一次结论，不能把 worker 标记抹掉",
);

// ——— 角色表：nodeId → 归一角色（不再是 worker 布尔表） ———
assert.match(
  panel,
  /useState<Record<string, NormalizedNodeRole>>\(\{\}\)/,
  "角色必须按 nodeId 存归一角色：布尔表会丢掉 controller / edge",
);
assert.doesNotMatch(panel, /workerNodeIds/, "旧的 worker 布尔表必须移除");
assert.match(panel, /normalizeNodeRole\(role\)/, "探活结果必须走 normalizeNodeRole 归一");
assert.match(
  panel,
  /setNodeRoles\(\(prev\) => \(prev\[n\.id\] === normalized \? prev : \{ \.\.\.prev, \[n\.id\]: normalized \}\)\)/,
  "角色没变就复用旧表，变化才整表更新",
);
assert.match(
  panel,
  /isWorkerNodeRole\(nodeRole\(node\)\)/,
  "只有确认为 worker 才把状态改成「运行节点」，edge/controller/未知都是「在线」",
);
assert.match(panel, /if \(role === "controller"\) return \{ text: t\("nodeManager\.roleController"\)/, "controller 必须渲染角色标签");
assert.match(panel, /if \(role === "edge"\) return \{ text: t\("nodeManager\.roleEdge"\)/, "edge 必须渲染角色标签");
assert.match(panel, /if \(role === "worker"\) return \{ text: t\("nodeManager\.workerNode"\)/, "worker 必须渲染角色标签");
assert.match(panel, /isWorkerNodeRole/, "worker 才隐藏前端入口的规则必须由归一角色驱动，edge 照常显示");

// ——— 本机身份区：挂在节点列表上方 ———
assert.match(panel, /import \{ LocalIdentitySection \} from "\.\/LocalIdentitySection"/, "面板必须引用 LocalIdentitySection");
assert.match(panel, /<LocalIdentitySection \/>/, "本机身份区必须挂载在面板内");
assert.match(panel, /appPath\("\/local\/api\/status"\)/, "必须读取本机状态");
assert.match(panel, /appPath\("\/local\/api\/profiles"\)/, "必须读取配置档列表");
assert.match(panel, /appPath\("\/local\/api\/profiles\/activate"\)/, "切换配置档必须走 activate 接口");
assert.match(panel, /appPath\("\/local\/api\/restart"\)/, "必须提供本机重启入口");
assert.match(panel, /"X-MindFS-Local": "1"/, "本地写操作必须带 X-MindFS-Local 头");
assert.match(panel, /403\/404/, "403/404 分支必须明确处理（远程访问 / 旧版本）");
assert.match(panel, /setPhase\("hidden"\)/, "403/404 或网络失败必须静默隐藏整段");

// ——— i18n：角色与身份区键两侧都有 ———
const zhWorkspace = read("src/i18n/locales/zh-CN-workspace.ts") + read("src/i18n/locales/zh-CN-nodes.ts");
const enWorkspace = read("src/i18n/locales/en-US-workspace.ts") + read("src/i18n/locales/en-US-nodes.ts");
for (const key of ["nodeManager.roleController", "nodeManager.roleEdge"]) {
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  assert.match(zhWorkspace, new RegExp(`"${escaped}"`), `zh-CN 缺少 ${key}`);
  assert.match(enWorkspace, new RegExp(`"${escaped}"`), `en-US 缺少 ${key}`);
}
for (const key of [
  "deviceIdentity.title",
  "deviceIdentity.current",
  "deviceIdentity.active",
  "deviceIdentity.switch",
  "deviceIdentity.restart",
  "deviceIdentity.restartNeeded",
  "deviceIdentity.busy",
  "deviceIdentity.unavailable",
  "deviceIdentity.confirmSwitch",
  "deviceIdentity.confirmRestart",
  "deviceIdentity.switched",
  "deviceIdentity.explicit",
  "deviceIdentity.controllerUrl",
  "deviceIdentity.lastError",
]) {
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  assert.match(zhWorkspace, new RegExp(`"${escaped}"`), `zh-CN 缺少 ${key}`);
  assert.match(enWorkspace, new RegExp(`"${escaped}"`), `en-US 缺少 ${key}`);
}

// ——— 面板：不得把节点列表镜像进 state ———
// 镜像会变陈旧：改完名面板不刷新，要重载页面才显示。
assert.match(panel, /const nodes = getNodes\(\);/, "面板必须在渲染时直读节点列表");
assert.doesNotMatch(panel, /useState<NodeConnection\[\]>/, "面板不得把节点列表镜像进 state");
assert.match(panel, /addEventListener\("mindfs:nodes-changed"/, "面板必须订阅节点变化并强制重渲染");

// ——— 面板：顺序编辑（首行固定） ———
// 主控置顶由服务端保证；面板只提供上移/下移，且首行与「挤进首行」都不可用。
assert.match(panel, /const canMoveUp = index > 1;/, "首行与第二行的上移必须不可用");
assert.match(panel, /const canMoveDown = index > 0 && index < count - 1;/, "首行不能下移");
assert.match(panel, /onClick=\{\(\) => void handleMove\(node, "up"\)\}/, "上移按钮必须走 handleMove");
assert.match(panel, /onClick=\{\(\) => void handleMove\(node, "down"\)\}/, "下移按钮必须走 handleMove");
assert.match(
  panel,
  /isSelfNodeConnection\(node\)/,
  "本机判定必须看连接身份：边缘的本机行在共享表里是随机 uuid + instanceId",
);

console.log("node-manager-panel.test.mjs: OK");
});
