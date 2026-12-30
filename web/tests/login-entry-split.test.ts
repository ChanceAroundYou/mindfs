import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { describe, expect, it } from "vitest";
import { buildServiceWorker } from "../vite.config";
import { listShellBundleAssets, listWorkspaceBundleAssets } from "../precacheAssets";

function worker(version: string, stores: Map<string, Map<string, unknown>>, failWorkspace = false) {
  const listeners = new Map<string, (event: any) => void>();
  const caches = {
    keys: async () => [...stores.keys()],
    open: async (key: string) => {
      if (!stores.has(key)) stores.set(key, new Map());
      const entries = stores.get(key)!;
      return {
        match: async (url: string) => entries.get(url),
        put: async (url: string, value: unknown) => { entries.set(url, value); },
        addAll: async (urls: string[]) => {
          if (failWorkspace && urls.some((url) => url.endsWith("App.js"))) throw new Error("offline");
          urls.forEach((url) => entries.set(url, true));
        },
      };
    },
  };
  const self = {
    location: { href: "https://example.test/mindfs/service-worker.js", origin: "https://example.test" },
    registration: { scope: "https://example.test/mindfs/" },
    addEventListener: (name: string, listener: (event: any) => void) => listeners.set(name, listener),
    skipWaiting: async () => {},
  };
  runInNewContext(buildServiceWorker(["./index.html", "./assets/index.js"], ["./assets/App.js"], version), { self, caches, URL, Response });
  return async (name: string, data?: unknown) => {
    let pending: Promise<unknown> = Promise.resolve();
    listeners.get(name)!({ data, waitUntil: (promise: Promise<unknown>) => { pending = promise; } });
    return pending;
  };
}

describe("login entry split", () => {
  it("caches deferred views with the workspace including canvas CSS but not optional languages", () => {
    const assets = listWorkspaceBundleAssets({
      "App.js": { fileName: "App.js", type: "chunk", facadeModuleId: "/src/App.tsx" },
      "edit.js": { fileName: "edit.js", type: "chunk", moduleIds: ["/src/components/editor/CodeTextEditor.tsx"], imports: ["shared.js"] },
      "flow.js": { fileName: "flow.js", type: "chunk", moduleIds: ["/src/components/task/WorkflowCanvas.tsx"], viteMetadata: {importedCss: new Set(["flow.css"])} },
      "board.js": { fileName: "board.js", type: "chunk", moduleIds: ["/src/components/task/TaskBoardView.tsx"], imports: ["shared.js"] },
      "draft.js": { fileName: "draft.js", type: "chunk", moduleIds: ["/src/components/task/WorkflowDraftEditor.tsx"], imports: ["shared.js"] },
      "sidebar.js": { fileName: "sidebar.js", type: "chunk", moduleIds: ["/src/components/app/FileTreePanel.tsx"], imports: ["shared.js"] },
      "sheet.js": { fileName: "sheet.js", type: "chunk", moduleIds: ["/src/components/app/SessionSheet.tsx"], imports: ["shared.js"] },
      "session.js": { fileName: "session.js", type: "chunk", moduleIds: ["/src/components/session/SessionViewer.tsx"], imports: ["shared.js"] },
      "flow.css": { fileName: "flow.css", type: "asset" },
      "shared.js": { fileName: "shared.js", type: "chunk" },
      "lang.js": { fileName: "lang.js", type: "chunk" },
    });
    expect(assets).toEqual(["./App.js", "./board.js", "./draft.js", "./edit.js", "./flow.css", "./flow.js", "./session.js", "./shared.js", "./sheet.js", "./sidebar.js"]);
  });
  it("loads the workspace only when AuthGate renders its children", () => {
    const main = readFileSync(new URL("../src/main.tsx", import.meta.url), "utf8");
    const gate = readFileSync(new URL("../src/components/account/AuthGate.tsx", import.meta.url), "utf8");
    expect(main).toMatch(/lazy\(\(\) =>/);
    expect(main).toMatch(/import\("\.\/App"\)\.then\(\(\{ App \}\) => \{[\s\S]*postMessage/);
    expect(main).toMatch(/setTimeout\(\(\) => \{[\s\S]*requestIdleCallback\(cacheWorkspace, \{ timeout: 15000 \}\)[\s\S]*\}, 8000\)/);
    expect(main).not.toMatch(/import\s+\{\s*App\s*\}\s+from/);
    expect(main).toMatch(/<AuthGate>[\s\S]*<App /);
    expect(gate).toMatch(/state === "open"[\s\S]*?\{children\}/);
  });

  it("waits to mount the file session drawer until it can be used", () => {
    const source = readFileSync(new URL("../src/app/AppRootView.tsx", import.meta.url), "utf8");
    expect(source).toMatch(/drawer=\{isDrawerOpen && mainView === "files" \? [\s\S]*?SessionSheet[\s\S]*?: null\}/);
  });

  it("pre-caches the static entry dependency graph but not dynamic workspace chunks", () => {
    expect(listShellBundleAssets({
      "assets/index-a.js": { fileName: "assets/index-a.js", type: "chunk", isEntry: true, imports: ["assets/shared-b.js"], viteMetadata: { importedCss: new Set(["assets/index-a.css"]) } },
      "assets/shared-b.js": { fileName: "assets/shared-b.js", type: "chunk", imports: ["assets/vendor-c.js"] },
      "assets/vendor-c.js": { fileName: "assets/vendor-c.js", type: "chunk" },
      "assets/App-d.js": { fileName: "assets/App-d.js", type: "chunk" },
      "assets/index-a.css": { fileName: "assets/index-a.css", type: "asset" },
    })).toEqual(["./assets/index-a.css", "./assets/index-a.js", "./assets/shared-b.js", "./assets/vendor-c.js"]);
  });

  it("prepares App assets without duplicating the shell or eagerly fetching math fonts", () => {
    const bundle = {
      "assets/App.js": { fileName: "assets/App.js", type: "chunk", facadeModuleId: "/project/src/App.tsx", imports: ["assets/shared.js"], dynamicImports: ["assets/plugin.js"], viteMetadata: { importedCss: new Set(["assets/app.css"]), importedAssets: new Set(["assets/logo.svg"]) } },
      "assets/shared.js": { fileName: "assets/shared.js", type: "chunk", referencedFiles: ["assets/worker.js"], imports: ["assets/index.js"] },
      "assets/index.js": { fileName: "assets/index.js", type: "chunk", isEntry: true },
      "assets/app.css": { fileName: "assets/app.css", type: "asset", source: "@font-face{src:url(/mindfs/assets/font.woff2)}" },
      "assets/logo.svg": { fileName: "assets/logo.svg", type: "asset" },
      "assets/font.woff2": { fileName: "assets/font.woff2", type: "asset" },
      "assets/worker.js": { fileName: "assets/worker.js", type: "asset" },
      "assets/plugin.js": { fileName: "assets/plugin.js", type: "chunk" },
    };
    expect(listWorkspaceBundleAssets(bundle)).toEqual(["./assets/App.js", "./assets/app.css", "./assets/logo.svg", "./assets/shared.js", "./assets/worker.js"]);
    expect(listWorkspaceBundleAssets({
      "assets/App.js": { fileName: "assets/App.js", type: "chunk", facadeModuleId: null, moduleIds: ["/project/src/App.tsx"] },
    })).toEqual(["./assets/App.js"]);
    expect(() => listWorkspaceBundleAssets({})).toThrow("App entry chunk missing");
  });

  it("prepares the split workspace when upgrading a legacy monolithic cache", async () => {
    const stores = new Map<string, Map<string, unknown>>([["mindfs-shell-legacy", new Map([["https://example.test/mindfs/index.html", true]])]]);
    const next = worker("new", stores);
    await next("install");
    expect(stores.get("mindfs-shell-new")!.has("https://example.test/mindfs/assets/App.js")).toBe(true);
  });

  it("does not preload the workspace when upgrading an unused split shell", async () => {
    const stores = new Map<string, Map<string, unknown>>();
    await worker("one", stores)("install");
    await worker("two", stores)("install");
    expect(stores.get("mindfs-shell-two")!.has("https://example.test/mindfs/assets/App.js")).toBe(false);
  });

  it("caches workspace after use and carries it through a worker upgrade", async () => {
    const stores = new Map<string, Map<string, unknown>>();
    const first = worker("one", stores);
    await first("install");
    const app = "https://example.test/mindfs/assets/App.js";
    expect(stores.get("mindfs-shell-one")!.has(app)).toBe(false);
    await first("message", { type: "mindfs:cache-workspace" });
    expect(stores.get("mindfs-shell-one")!.has(app)).toBe(true);
    const next = worker("two", stores);
    await next("install");
    expect(stores.get("mindfs-shell-two")!.has(app)).toBe(true);
  });

  it("uses the runtime response without downloading the app twice", async () => {
    const app = "https://example.test/mindfs/assets/App.js";
    const stores = new Map<string, Map<string, unknown>>([["mindfs-runtime-one", new Map([[app, "loaded"]])]]);
    const first = worker("one", stores, true);
    await first("install");
    await first("message", { type: "mindfs:cache-workspace" });
    expect(stores.get("mindfs-shell-one")!.get(app)).toBe("loaded");
  });

  it("does not mark an incomplete workspace cache as ready", async () => {
    const stores = new Map<string, Map<string, unknown>>();
    const first = worker("one", stores, true);
    await first("install");
    await expect(first("message", { type: "mindfs:cache-workspace" })).rejects.toThrow("offline");
    expect(stores.get("mindfs-shell-one")!.has("https://example.test/mindfs/__mindfs_workspace_cached__")).toBe(false);
  });
});
