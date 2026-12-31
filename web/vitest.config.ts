import { configDefaults, defineConfig } from "vitest/config";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { redirectSingleFileModule } from "./tests/source-map.mjs";

const webRoot = path.dirname(fileURLToPath(import.meta.url));
const bundledSplitTests = [
  "action-handlers",
  "agent-config-lifecycle",
  "app-domain-layer",
  "app-root-selection",
  "app-session-layer",
  "app-state-domains",
  "app-state-refs",
  "app-view-composition",
  "document-preview-view",
  "managed-roots",
  "markdown-viewer",
  "realtime-ws-task-handlers",
  "send-message",
  "session-connection-outbound",
  "session-lifecycle",
  "session-pane",
  "session-stream-cache",
  "session-stream-timeline",
  "session-viewer-scroll",
].map((name) => `tests/${name}-split.test.mjs`);
const bundledSharedAnalysisTests = [
  "tests/naming-convention.test.mjs",
  "tests/ui-reuse.test.mjs",
];

const movedSourceModules = {
  name: "resolve-moved-source-modules-for-tests",
  enforce: "pre" as const,
  resolveId(source: string, importer?: string) {
    if (!importer || (!source.startsWith("./") && !source.startsWith("../"))) return null;
    const suffix = path.extname(source);
    if (!/^\.tsx?$/.test(suffix)) return null;
    const logicalPath = path.resolve(path.dirname(importer), source.slice(0, -suffix.length));
    const physicalPath = redirectSingleFileModule(logicalPath);
    if (!physicalPath || !physicalPath.startsWith(webRoot + path.sep)) return null;
    return physicalPath + suffix;
  },
};

export default defineConfig({
  cacheDir: path.join(webRoot, ".vite"),
  plugins: [movedSourceModules],
  test: {
    environment: "node",
    // Keep a separate VM context per file while reusing workers and external
    // modules. Bound the lifetime of workers with large ESM/TypeScript caches.
    pool: "vmThreads",
    poolOptions: { vmThreads: { memoryLimit: "450MB" } },
    poolMatchGlobs: [
      // The Tailwind plugin registers a Node loader. The other three compare
      // Node-native values with strict prototype checks across realm boundaries.
      // Vitest passes absolute paths to micromatch, so these patterns must be
      // rooted at webRoot instead of using relative globs.
      [path.join(webRoot, "tests/login-entry-split.test.ts"), "forks"],
      [path.join(webRoot, "tests/{frontend-split,mirror-publish,quick-switch}.test.mjs"), "forks"],
    ],
    exclude: [...configDefaults.exclude, ...bundledSplitTests, ...bundledSharedAnalysisTests],
    include: ["tests/**/*.test.ts", "tests/**/*.test.mjs"],
    clearMocks: false,
  },
});
