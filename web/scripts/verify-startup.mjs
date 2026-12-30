// Same production graph as vite build, without replacing installed assets.
import assert from "node:assert/strict";
import { gzipSync } from "node:zlib";
import { build } from "vite";

const { output } = await build({ logLevel: "error", build: { write: false, reportCompressedSize: false } });
const chunks = output.filter(item => item.type === "chunk");
const byName = new Map(chunks.map(item => [item.fileName, item]));
function containing(module) {
  const chunk = chunks.find(item => item.moduleIds.some(path => path.replaceAll("\\", "/").endsWith(module)));
  assert(chunk, "Missing " + module);
  return chunk;
}
function dependencies(roots) {
  const seen = new Set();
  function visit(chunk) {
    if (seen.has(chunk)) return;
    seen.add(chunk);
    for (const name of chunk.imports) if (byName.has(name)) visit(byName.get(name));
  }
  roots.forEach(visit);
  return seen;
}
const entry = dependencies(chunks.filter(item => item.isEntry));
const app = dependencies([containing("/src/App.tsx")]);
const gzip = graph => [...graph].reduce((sum, item) => sum + gzipSync(item.code).length, 0);
const taskBoard = dependencies([containing("/src/components/task/TaskBoardView.tsx")]);
const mobileWorkspace = new Set([...app, ...taskBoard]);
const workspace = gzip([...mobileWorkspace].filter(c => !entry.has(c)));
const worker = output.find(asset => asset.fileName === "service-worker.js");
assert(worker?.source, "Missing offline worker");
const workerText = Buffer.from(worker.source).toString();
for (const module of ["/editor/CodeTextEditor.tsx", "/task/WorkflowCanvas.tsx", "/task/WorkflowDraftEditor.tsx", "/app/FileTreePanel.tsx", "/app/SessionSheet.tsx", "/session/SessionViewer.tsx"]) {
  const feature = containing(module);
  assert(!entry.has(feature) && !app.has(feature), module + " is statically imported");
  assert(!mobileWorkspace.has(feature), module + " is loaded by the initial mobile workspace");
  for (const file of dependencies([feature])) {
    for (const asset of [file.fileName, ...file.viteMetadata.importedCss]) {
      assert(workerText.includes("./" + asset), "Missing offline dependency " + asset);
    }
  }
}
console.log({ shellGzip: gzip(entry), workspaceGzip: workspace, savingsPercent: (100 * (1 - workspace / 898402)).toFixed(2) });
assert(workspace <= 763300, "Workspace JS gzip budget exceeded");
assert(gzip(entry) + workspace <= 142923 + 763300, "Combined startup JS gzip budget exceeded");
