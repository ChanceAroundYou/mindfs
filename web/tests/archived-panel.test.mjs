import assert from "node:assert/strict";
import { test } from "vitest";
import fs from "./source-map-fs.mjs";
import path from "node:path";

/**
 * 「已归档对话」视图的形状契约。
 *
 * 这条守的是一条**否定式**需求：归档不能做成全屏浮层。
 * 但「不遮挡主面板/左栏」和「要蒙一层半透明黑、透出底下的列表」并不矛盾 ——
 * 关键是遮罩与面板都用 absolute 钉在**右栏自己那根列**里（AppShell 的
 * rightStyle 带 position: relative），作用域只到右栏。
 * 所以这里断言「不是 fixed / 不按视口铺开」，同时断言遮罩和上浮都在。
 *
 * **只钉行为，不钉取值。** 面板沉下 48px 还是 56px、缓动走 linear 还是 spring、
 * 遮罩黑到 0.42 还是 0.5、收起按钮的 chevron 画多长 —— 改了都不该让这里变红，
 * 那些是调参不是 bug。凡是「换个数/换个曲线就红」的断言都已经删掉了。
 *
 * 反过来，凡是「改坏了会重演某个旧 bug」的都留着，且每条都注明那个 bug。
 */

const read = (rel) =>
  fs.readFileSync(path.resolve(import.meta.dirname, "../", rel), "utf8");

const panel = read("src/components/ArchivedSessionsPanel.tsx");
const hook = read("src/app/useSessionSidebarView.tsx");

test("归档视图不做全屏浮层", () => {
  assert.doesNotMatch(panel, /position: "fixed"/, "全视口浮层会把主面板和左栏一起盖住");
  assert.doesNotMatch(panel, /100vh/, "不得按视口高度铺开");
});

test("归档视图所有项目无条件默认折叠，每次打开复位", () => {
  assert.ok(panel.includes("defaultProjectCollapsed"), "归档面板必须请求项目默认折叠");
  assert.ok(
    panel.includes('projectExpansionResetKey={isOpen ? "open" : "closed"}'),
    "每次打开/关闭都换复位键，手动展开不会留到下次",
  );
  const listHook = read("src/components/session/useMultiProjectSessionList.ts");
  assert.ok(
    listHook.includes("defaultProjectCollapsed ? {} : loadExpandedMap("),
    "归档视图不读主列表持久化展开态",
  );
  assert.ok(
    listHook.includes("if (defaultProjectCollapsed) return;"),
    "归档视图的手动展开不写回主列表",
  );
  assert.ok(listHook.includes("setExpandedProjects({});"), "复位键变化时清空展开态");
  assert.ok(
    listHook.includes("!defaultProjectCollapsed && group === orderedGroups[0]"),
    "归档视图的缺省展开态是折叠",
  );
  const mainList = read("src/components/session/SessionList.tsx");
  assert.doesNotMatch(mainList, /defaultProjectCollapsed/, "主列表仍走原有展开态");
});

test("遮罩罩住右栏、半透明、点它收起、跟着淡入淡出", () => {
  assert.match(panel, /data-archived-panel="scrim"/);
  const at = panel.indexOf('data-archived-panel="scrim"');
  const body = panel.slice(at, panel.indexOf("/>", at));
  assert.match(body, /position: "absolute",\s*inset: 0/, "遮罩必须铺满右栏整列");
  // 「半透明黑」是行为，黑到多少是小节。alpha 必须落在 (0,1)：
  // 1 会把底下的会话列表盖死，0 等于没画。
  const alpha = body.match(/background: "rgba\(\s*0,\s*0,\s*0,\s*([\d.]+)\s*\)"/);
  assert.ok(alpha, "遮罩底色应为黑色 rgba");
  assert.ok(
    Number(alpha[1]) > 0 && Number(alpha[1]) < 1,
    `遮罩应半透明（alpha 落在 0~1 之间），实得 ${alpha[1]}`,
  );
  assert.match(body, /onClick=\{onClose\}/, "点遮罩收起");
  // 不透明度跟着 isOpen 走才谈得上「淡入淡出」；瞬时满不透明是闪烁的一半来源。
  assert.match(body, /opacity: isOpen \? 1 : 0/, "遮罩要跟着开合淡入淡出");
});

test("面板靠 transition 在终态之间移动，不是只进不退的 animation", () => {
  // animation 只能播进场；关闭时整层卸载就是硬切 —— 闪烁的一半来源。
  assert.match(panel, /data-archived-panel="sheet"/);
  // 只做竖直位移。scale 是第二个方向的运动，叠上去读起来就是「在缩放」。
  assert.doesNotMatch(panel, /scale\(/, "不该再有缩放动画");
  const at = panel.indexOf('data-archived-panel="sheet"');
  const body = panel.slice(at, panel.indexOf(">", at));
  // 开合两个终态都必须存在**且不同**：关闭态若与开启态同值，退场就没有起点，
  // 又回到「进场瞬间、退场才有过渡」。具体沉多少 px 不管。
  const transform = body.match(
    /transform: isOpen \? "translateY\(([^)]*)\)" : "translateY\(([^)]*)\)"/,
  );
  assert.ok(transform, "sheet 的 transform 应由 isOpen 决定两个 translateY 终态");
  assert.notEqual(transform[1], transform[2], "关闭态与开启态位移相同 = 退场没有起点");
  // 旧的单向关键帧不该回来
  assert.doesNotMatch(panel, /animation: "mindfs-archived-rise/);
  assert.doesNotMatch(read("src/index.css"), /mindfs-archived-rise/, "旧关键帧应已删");
});

test("进出共用一套时长，没有方向分支", () => {
  // 方向相关的分支不许回来：进、出各一套时长就会悄悄跑偏 —— 一侧改了另一侧忘了改。
  assert.doesNotMatch(panel, /OPEN_MS|CLOSE_MS|OPEN_EASE|CLOSE_EASE/);
  // 时长常量只能有一个。曲线取什么值不管（linear / ease / spring 都是调参）。
  const durations = panel.match(/_MS = \d+/g) || [];
  assert.equal(durations.length, 1, `只应有一个时长常量，实得 ${durations.join(", ")}`);
  // 遮罩与面板各一条 transition，且都走同一个 timing 串 —— 这才叫「共用一套」。
  // 只钉「引用了同一个变量」，不钉那串长什么样。
  assert.equal(
    (panel.match(/transition: `[^`]*\$\{timing\}`/g) || []).length,
    2,
    "遮罩与面板各一条 transition，且都引用同一个 timing",
  );
});

test("面板常驻 DOM：isOpen 直接当终态样式，没有两态和延迟卸载", () => {
  // 进场「几乎瞬间」的真正原因不是曲线，是进场起点不存在：早先拆成
  // entered + mounted，靠 rAF 隔一帧再 setEntered，浏览器不给这一帧时，
  // 挂载和切终态落在同一次绘制里，没有起点就没有 transition —— 面板直接「在」，
  // 而退场永远有起点，所以是「进场瞬间、退场慢慢」。这套两态 + 卸载定时器
  // 是那个 bug 本身，不能回来。
  // 注释里会正面提到这些被删掉的 API（「早先拆成 entered + mounted…」），
  // 所以先剥掉行注释再断言它们不在代码里。
  const code = panel.replace(/^\s*\/\/.*$/gm, "");
  assert.doesNotMatch(code, /requestAnimationFrame/, "延迟进场就是那个 bug 的成因");
  assert.doesNotMatch(code, /setTimeout/, "不再有延迟挂载/卸载");
  assert.doesNotMatch(code, /setEntered|setMounted/, "两态开关已删");
  // 终态样式直接由 isOpen 决定
  assert.match(panel, /opacity: isOpen \? 1 : 0/);
  // 收起后仍占整列但不透明、不吃点击，把交互还给底下的列表
  assert.match(panel, /pointerEvents: isOpen \? "auto" : "none"/);
  // 挂载交给组件自己，hook 不再条件渲染
  assert.match(hook, /<ArchivedSessionsPanel\s*\n\s*isOpen=\{archiveOpen\}/);
  assert.doesNotMatch(hook, /\{archiveOpen \? \(/);
});

test("归档层 absolute 盖满右栏列，不是跟会话列表并排的 flex item", () => {
  // 写成 flex item（flex:1）会跟列表上下分栏 —— 就是「堆在原有会话面板上方」
  // 那个 bug。它必须 absolute inset:0，浮在列表上面。
  assert.match(panel, /data-archived-panel="layer"[\s\S]*?position: "absolute",\s*inset: 0/);
  assert.doesNotMatch(
    panel.slice(panel.indexOf('data-archived-panel="layer"'), panel.indexOf('data-archived-panel="scrim"')),
    /flex: 1/,
    "归档层不能再是 flex item",
  );
  // 定位上下文与裁剪由 hook 里那层 wrapper 提供：没有 relative，inset:0 会一路
  // 找到视口（退化成全屏浮层）；没有 overflow:hidden，上浮的面板会溢出右栏。
  // 只取外层那个开标签 —— 内层还包着一层同样带 overflow:hidden 的 div，
  // 按整段切会把它的样式误当成外层的（那样「删掉外层的裁剪」测不出来）。
  const view = hook.slice(hook.indexOf("const archiveView = ("));
  const openTag = view.slice(0, view.indexOf(">", view.indexOf("style={{")));
  assert.match(openTag, /position: "relative"/, "wrapper 必须是定位上下文");
  assert.match(openTag, /overflow: "hidden"/, "wrapper 必须裁剪，否则面板溢出右栏");
  const shell = read("src/layout/AppShell.tsx");
  const rightStyle = shell.slice(
    shell.indexOf("const rightStyle"),
    shell.indexOf("const footerStyle"),
  );
  assert.match(rightStyle, /position: "relative"/, "右栏列必须是定位上下文");
});

test("收起按钮在标题栏里，点它是退回会话列表、不关掉整个右栏", () => {
  assert.match(panel, /data-archived-panel="header"/);
  assert.match(panel, /data-archived-panel="collapse"/);
  assert.match(panel, /aria-label=\{t\("sessionList\.archivedPanel\.collapse"\)\}/);
  const at = panel.indexOf('data-archived-panel="collapse"');
  const button = panel.slice(at, panel.indexOf("</button>", at));
  assert.match(button, /onClick=\{onClose\}/);
  // 图标要在，且方向必须是**朝下**。按形状判（顶点 y 最大），不钉坐标字面量：
  // 把 3.5 / 8 / 12.5 整体挪一两个单位、或者换个 viewBox，只要还是朝下就不该红。
  // 这条值存在，是因为这里翻过车：7253855 的提交信息写「改为指向右（原先朝下）」，
  // 而那次 diff 实际是把朝右改成了朝下，注释也跟着写成「朝右」—— 代码、消息、注释
  // 三处互相矛盾了几个月，没人发现（旧测试虽然在钉坐标，但断言消息同样写「应指向右」，
  // 等于用错的理由锁住了对的形状）。所以这里改成按方向判，理由写在断言里。
  const poly = button.match(/<polyline points="([^"]+)"/);
  assert.ok(poly, "收起按钮的 chevron 应为 polyline");
  const pts = poly[1].trim().split(/\s+/).map(Number);
  assert.equal(pts.length, 6, `polyline 应为三个点，实得 ${pts.length / 2} 个`);
  const [, y0, , y1, , y2] = pts;
  assert.ok(y1 > y0 && y1 > y2, `chevron 应朝下（中点 y 最大），实得 y=(${y0}, ${y1}, ${y2})`);
});

test("返回键/侧滑能退回会话列表", () => {
  // 不遮挡主面板 ≠ 不是一级视图：它占着右栏，得能退回去。
  // 只在展开时挂进返回栈：常驻 DOM 后，恒 true 会让退场途中也占着返回栈。
  assert.match(panel, /useBackLayer\(isOpen, onClose\)/);
});

test("归档视图不重复画一遍空操作栏", () => {
  // MultiProjectSessionList 顶部那排是搜索/导入入口，归档视图里用不上，
  // 视图自带标题栏，再画一条就是两条空头。
  const list = read("src/components/SessionList.tsx");
  assert.match(list, /hideHeader = false/);
  assert.match(list, /display: hideHeader \? "none" : "flex"/);
  assert.match(panel, /hideHeader/);
});

test("会话列表始终在归档层下面挂着", () => {
  // 浮层压不住列表：它盖的是自己那一层，列表是普通流内容（滚动位置/展开态不丢）。
  assert.match(hook, /\{sessionSidebar\}/);
  assert.doesNotMatch(hook, /flex: archiveOpen \?/);
});

test("归档视图挂在右栏 hook 里，不在 App 根上", () => {
  assert.match(hook, /<ArchivedSessionsPanel/);
  const app = read("src/App.tsx");
  assert.doesNotMatch(app, /<ArchivedSessionsPanel/, "面板不得再挂回 App 根");
  assert.match(app, /rightSidebar=\{sessionSidebar\}/);
});

test("没有归档会话的项目不显示（空分组被丢掉）", () => {
  const app = read("src/App.tsx");
  const start = app.indexOf("// 归档视图懒加载");
  assert.ok(start >= 0, "App.tsx 应有归档懒加载 effect");
  const body = app.slice(start, app.indexOf("}, [archiveOpen, archiveReloadToken])", start));
  assert.match(body, /if \(sessions\.length === 0\) return null;/);
  assert.match(body, /\.filter\(\(g\): g is MultiProjectSessionGroup => !!g\)/);
  // 一条归档都没有时面板也不推空视图
  assert.match(panel, /groups\.length === 0|emptyText/);
});

test("归档按全部项目查，不按多项目分组（含全部归档的项目不能漏）", () => {
  // 会话被全部归档 → 该项目从多项目分组消失 → 按分组查会漏掉它的归档行，
  // 也就再也没法取消归档。必须按 managedRoot 全集查。
  const app = read("src/App.tsx");
  const start = app.indexOf("// 归档视图懒加载");
  const body = app.slice(start, app.indexOf("}, [archiveOpen, archiveReloadToken])", start));
  assert.match(body, /managedRootIdsRef\.current/);
  assert.doesNotMatch(body, /multiProjectSessionGroupsRef/);
});

test("面板复用主列表的项目分组，且不再有嵌套归档入口", () => {
  assert.match(panel, /<MultiProjectSessionList/);
  assert.doesNotMatch(panel, /onToggleArchive/);
  assert.doesNotMatch(panel, /archivedSessions=/);
});

test("归档入口在顶栏：搜索图标右边，只留图标且与搜索同尺寸", () => {
  // 2026-09-29 用户要求：归档入口从列表末尾挪到顶栏、搜索图标右边，去掉文字只留图标。
  // 原来挂在列表里，吸不吸底都跟着项目列表跑，得滚动才看得到。
  const list = read("src/components/SessionList.tsx");
  const fn = list.slice(list.indexOf("function ArchiveHeaderButton({"));
  const body = fn.slice(0, fn.indexOf("\n}\n"));
  assert.match(body, /data-archive-entry="open"/, "入口仍需带这个标记供定位");
  // 尺寸必须与搜索按钮一致，否则两个图标并排会一高一低。
  // 比的是「两者相等」而不是「都是 34px」：具体尺寸是设计调参，一致性才是行为。
  const styles = read("src/components/session/sessionListStyles.ts");
  assert.match(styles, /sessionHeaderButton[\s\S]*width: "34px", height: "34px", minWidth: "34px"/);
  assert.match(body, /style=\{sessionHeaderButton\}/);
  for (const name of ["SessionList", "MultiProjectSessionList"]) {
    const source = read("src/components/session/" + name + ".tsx");
    const searchAt = source.indexOf("onClick={onSearchToggle}");
    assert.match(source.slice(searchAt, source.indexOf("</button>", searchAt)), /sessionHeaderButton/);
  }
  // 只留图标：文字只能走 aria-label / title，不能作为可见内容
  assert.match(body, /aria-label=\{t\("sessionList\.archive"\)\}/);
  assert.match(body, /title=\{t\("sessionList\.archive"\)\}/);
  assert.doesNotMatch(body, />\s*\{?t\("sessionList\.archive"\)\}?\s*</, "按钮内不得有可见文字");

  // 列表末尾的入口行必须彻底消失：它挂在滚动容器里，会被内容顶走、
  // 也会随「有无会话」分支消失。
  assert.doesNotMatch(list, /ArchiveEntryRow/, "列表末尾的归档行应已移除");
  // 两处接线都必须落在各自列表的顶栏里（各自第一个滚动容器之前）。
  // 不能按 data-archive-entry 找使用点 —— 那个标记只在组件定义里出现一次，
  // 拿它去「滚动容器窗口里搜」永远搜不到，等于没测。
  const split = list.indexOf("export function MultiProjectSessionList");
  for (const [chunk, label] of [
    [list.slice(0, split), "SessionList"],
    [list.slice(split), "MultiProjectSessionList"],
  ]) {
    const at = chunk.indexOf("<ArchiveHeaderButton");
    const scroller = chunk.indexOf('overflow: "auto"');
    assert.ok(at >= 0, `${label} 应接入归档入口`);
    assert.ok(
      scroller === -1 || at < scroller,
      `${label}: 归档入口必须在顶栏，不能在滚动内容里（否则得滚到列表末尾才看得到）`,
    );
  }
});

test("顶栏归档入口必须在搜索三元分支之外，两种列表都接了", () => {
  const list = read("src/components/SessionList.tsx");
  // 搜索结果态下顶栏是返回箭头，归档入口若放进那个三元分支会随搜索一起消失。
  const entries = list.match(/<ArchiveHeaderButton onOpen=\{onOpenArchivePanel\} \/>/g) || [];
  assert.equal(entries.length, 2, "SessionList 和 MultiProjectSessionList 各接一处");
  for (const at of entries) {
    const idx = list.indexOf(at);
    const before = list.slice(Math.max(0, idx - 2600), idx);
    // 该位置之前必须已经闭合过 searchResultsMode 三元分支
    assert.ok(before.includes(")}"), "归档入口应排在搜索三元分支之外");
  }
});

test("归档入口与搜索按钮同属一个分组：顶栏 space-between 不会把它推到中间", () => {
  // 顶栏是 justify-content: space-between，每个直接子元素各占一格均分。
  // 归档入口若自成一路（自带外层 div 或排在搜索组外），就会被甩到正中间
  // —— 实测离放大镜 117px。必须嵌进搜索按钮所在的那个 div 才能紧贴。
  const list = read("src/components/SessionList.tsx");
  const uses = [...list.matchAll(/<ArchiveHeaderButton onOpen=\{onOpenArchivePanel\} \/>/g)];
  assert.equal(uses.length, 2, "两个列表各接一处");
  for (const use of uses) {
    const WINDOW = 1800; // 搜索按钮连 SVG path 有千余字符
    // 必须在 onSearchToggle 那个搜索按钮的闭合之后、其父 div 闭合之前
    assert.ok(
      /onSearchToggle[\s\S]*<\/button>[\s\S]{0,200}ArchiveHeaderButton/.test(list.slice(Math.max(0, use.index - WINDOW), use.index + 60)),
      "归档入口应紧跟在搜索按钮之后、同属其父 div",
    );
  }
  // 组件本身不得再自带外层包装（那会让它脱离搜索分组）
  const fn = list.slice(list.indexOf("function ArchiveHeaderButton({"));
  const body = fn.slice(0, fn.indexOf("\n}\n"));
  assert.doesNotMatch(body, /<div[^>]*>\s*<button/, "按钮外不应再包一层 div");
});

test("面板文案两种语言都有", () => {
  for (const locale of ["zh-CN", "en-US"]) {
    const src = read(`src/i18n/locales/${locale}.ts`);
    assert.match(src, /"sessionList\.archivedPanel\.title":/);
    assert.match(src, /"sessionList\.archivedPanel\.collapse":/);
    assert.match(src, /"sessionList\.archivedPanel\.empty":/);
  }
});

// G-SP 2026-11-29：收展图标移到灯/时间左侧，三态循环；选中底铺满整行。
test("子会话收展图标在灯/时间左侧，按三态循环，选中底覆盖整行", () => {
  const card = read("src/components/session/SessionCard.tsx");
  const toggleAt = card.indexOf("{childToggle && onToggleChildTree ?");
  const statusAt = card.indexOf("{!editing ? (");
  const menuAt = card.indexOf("<SessionCardOverflowMenu");
  assert.ok(toggleAt > 0, "卡片必须渲染收展图标按钮");
  assert.ok(toggleAt < statusAt, "收展图标必须在状态灯/时间左侧");
  assert.ok(statusAt < menuAt, "灯/时间在三点菜单左侧");
  assert.match(card, /<ChildTreeChevronIcon mode=\{childToggle\.mode\} \/>/, "图标直接接收三态");
  assert.match(card, /childTreeModeLabel\(childToggle, t\)/, "三态各有独立文案");
  const icons = read("src/components/session/sessionListShared.tsx");
  assert.ok(toggleAt < card.indexOf("<SessionCardIcon"), "子会话树开关放在会话名称和图标左侧");
  assert.match(icons, /mode !== 2.*<ChevronIcon open=\{mode === 1\}/, "前两态使用标准方向");
  assert.match(icons, /m4 4 4 4 4-4[\s\S]{0,80}m4 9 4 4 4-4/, "全展开是双下箭头");

  const outer = card.slice(card.indexOf("return ("), card.indexOf("data-session-top-space"));
  const inner = card.slice(card.indexOf("data-session-top-space"), card.indexOf("<SessionCardIcon"));
  assert.match(outer, /background: rowBackground/, "选中/悬停底铺满整行（含时间列与三点菜单）");
  assert.doesNotMatch(inner, /background: rowBackground/, "内层名字盒不再单独画一块底");
});

test("ToggleRowButton 只剩「加载更多」，不再承担收展", () => {
  // 文本收展按钮已删除；这一行只在展开后还有下一批时出现，是纯加载入口。
  // 行内不再套可点子元素：嵌套 button 是非法 HTML，浏览器会把子元素拆出来，
  // 事件到不了父级（「只能展开、收不回去」的根因）。
  const shared = read("src/components/session/sessionListShared.tsx");
  const fn = shared.slice(shared.indexOf("export function ToggleRowButton({"));
  const body = fn.slice(0, fn.indexOf("\n}\n"));
  const code = body.replace(/^\s*\/\/.*$/gm, "");
  assert.doesNotMatch(code, /<button[\s\S]*<button/, "按钮里不能再套按钮");
  assert.doesNotMatch(code, /stopPropagation/, "不再需要靠阻止冒泡来隔离子按钮");
  assert.doesNotMatch(code, /role="button"/, "行内不再有第二个可点元素");
  assert.doesNotMatch(code, /onCollapse/, "文本行不再有收起分支");
  assert.doesNotMatch(code, /showCollapseIcon/, "文本行不再渲染收起图标");
  assert.equal((code.match(/onClick=/g) || []).length, 1, "整行只有一个点击入口");
});

test("只有卡片上的收展图标，没有「全部收起」兜底行", () => {
  // 2026-09-28 用户明确要求删掉「全部收起」：它收的是**项目分组**的展开态，
  // 收不了子会话 —— 名字骗人，做的事又不是子会话。
  const list = read("src/components/session/SessionList.tsx");
  const multiList = read("src/components/session/MultiProjectSessionList.tsx");
  const code = list.replace(/^\s*\/\/.*$/gm, "");
  assert.doesNotMatch(code, /function CollapseAllRow/, "兜底行组件要删掉");
  assert.doesNotMatch(code, /data-collapse-all/, "不得再有 data-collapse-all 标记");
  assert.doesNotMatch(code, /const anyExpanded/, "不再有为此存在的聚合判定");
  assert.doesNotMatch(code, /const collapseAll = /, "不再有 collapseAll");
  for (const locale of ["zh-CN", "en-US"]) {
    assert.doesNotMatch(
      read(`src/i18n/locales/${locale}.ts`),
      /collapseAllChildren/,
      "i18n 里的兜底文案应一并删掉",
    );
  }
  // 两个列表都只经同一个 cycleChild 接线；不再有独立的 collapse-child 通道。
  assert.doesNotMatch(code, /onCollapse=/, "列表里不再有 onCollapse 接线");
  assert.doesNotMatch(multiList.replace(/^\s*\/\/.*$/gm, ""), /onCollapse=/, "多项目列表不再有 onCollapse 接线");
  assert.match(code, /childTree\.cycleChild\(item\.session, item\.childToggle\)/, "单项目三态循环走共享 hook");
  assert.match(
    multiList,
    /cycleChild\(item\.session, item\.childToggle, group\.rootId, groupNodeId\)/,
    "多项目三态循环带 rootId 和 nodeId",
  );
});

test("文本行只在全展开且还有下一批时出现，只做加载更多", () => {
  const childTree = read("src/components/session/useSessionChildTree.ts");
  assert.match(
    childTree,
    /if \(mode === 2 && childrenHasMore\[key\]\) \{\s*rows\.push\(\{ type: "child-toggle", parent: item \}\);/,
    "加载更多行只在全展开且 hasMore 时出现",
  );
  const list = read("src/components/session/SessionList.tsx");
  const multiList = read("src/components/session/MultiProjectSessionList.tsx");
  for (const source of [list, multiList]) {
    assert.match(source, /<SessionListRow/);
    const code = read("src/components/session/SessionListRow.tsx") + source.replace(/^\s*\/\/.*$/gm, "");
    assert.match(code, /t\("sessionList\.loadMoreChildren"\)/, "文本行保留加载更多文案");
    assert.doesNotMatch(code, /sessionList\.remainingChildren/, "不再显示「还有 N 个」文本收展行");
    assert.doesNotMatch(code, /sessionList\.expandChildren/, "列表不再渲染文本展开按钮");
  }
});

test("buildRows 的读键与写键用同一个 stateKey 调用形状（含 nodeId）", () => {
  const multiList = read("src/components/session/MultiProjectSessionList.tsx");
  const childTree = read("src/components/session/useSessionChildTree.ts");
  assert.match(
    childTree,
    /const key = stateKey\(item, scope\);/,
    "共享 buildRows 必须通过同一个 stateKey 读取作用域状态",
  );
  assert.match(
    childTree,
    /const key = stateKey\(parent, scope\);/,
    "共享 cycleChild 必须通过同一个 stateKey 写入作用域状态",
  );
  assert.match(
    multiList,
    /cycleChild\(item\.session, item\.childToggle, group\.rootId, groupNodeId\)/,
    "多项目三态循环必须传 rootId 和 nodeId",
  );
});
