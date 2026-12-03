// 会话列表写入口（`src/app/appSessionWrites.ts`）的测试替身。
//
// 状态归一之后，app 层不再直接持有 `setSessions`，而是拿到写入口对象。
// 测试要替换的正是这一层：语义仍来自生产里那同一份纯函数（含 mergeSessionItems
// 的合并/排序/迟滞规则），列表状态由测试自己持有。
//
// 用法：
//   const writes = createSessionWrites({
//     read: () => ctx.refs.sessionsRef.current,
//     write: (next) => { ctx.refs.sessionsRef.current = next; },
//   });
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";
import { rawReadFileSync, WEB_ROOT } from "./source-map.mjs";

function transpile(file) {
  const sourcePath = path.join(WEB_ROOT, file);
  const compiled = ts.transpileModule(rawReadFileSync(sourcePath, "utf8"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const sandbox = {
    exports: {},
    module: { exports: {} },
    require(specifier) {
      if (String(specifier).includes("sessionListMerge")) return mergeExports;
      throw new Error(`Unexpected module import: ${specifier}`);
    },
  };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  // 编译后的 CJS 写入的是 vm 里的 `exports` 全局（即 sandbox.exports）。
  return sandbox.exports;
}

let mergeExports = null;
let writesExports = null;

function loadWrites() {
  if (!writesExports) {
    mergeExports = transpile("src/services/session/sessionListMerge.ts");
    writesExports = transpile("src/app/appSessionWrites.ts");
  }
  return writesExports;
}

/**
 * 建一个写入口替身。`read` / `write` 对接测试自己的列表状态；
 * `applyPins` 默认原样返回（不置顶），需要钉置顶行为时传入测试自己的快照函数。
 */
export function createSessionWrites({ read, write, applyPins = (items) => items }) {
  const w = loadWrites();
  const pins = (items, rootId) => applyPins(items, rootId);
  return {
    mergeIncoming: (incoming) => write(w.writeMergeIncoming(read(), incoming)),
    replacePage: (incoming, rootId) => write(w.writeReplacePage(incoming, pins, rootId)),
    mergePage: (incoming, rootId) => write(w.writeMergePage(read(), incoming, pins, rootId)),
    replacePageKeepContext: (incoming, rootId) =>
      write(w.writeReplacePageKeepContext(read(), incoming, pins, rootId)),
    clearPage: () => write(w.writeClearPage()),
    patchItems: (match, patch) => write(w.writePatchItems(read(), match, patch)),
    canonicalPatch: (match, patch) => write(w.writeCanonicalPatch(read(), match, patch)),
    removeItems: (match) => write(w.writeRemoveItems(read(), match)),
  };
}
