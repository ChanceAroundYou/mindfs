import path from "node:path";

export type BundleItem = {
  fileName: string;
  type: string;
  imports?: string[];
  referencedFiles?: string[];
  isEntry?: boolean;
  moduleIds?: string[];
  facadeModuleId?: string | null;
  source?: string | Uint8Array;
  viteMetadata?: { importedCss?: Set<string>; importedAssets?: Set<string> };
};

function staticBundleAssets(bundle: Record<string, BundleItem>, roots: string[]): string[] {
  const files = new Set<string>();
  const visit = (fileName: string) => {
    if (files.has(fileName)) return;
    const item = bundle[fileName];
    if (!item || fileName.endsWith(".map")) return;
    files.add(fileName);
    for (const dependency of item.imports ?? []) visit(dependency);
    for (const dependency of item.referencedFiles ?? []) visit(dependency);
    for (const css of item.viteMetadata?.importedCss ?? []) visit(css);
    for (const asset of item.viteMetadata?.importedAssets ?? []) visit(asset);
    // CSS url() paths can contain the deployment prefix or be relative.
    if (fileName.endsWith(".css") && item.source != null) {
      const css = typeof item.source === "string" ? item.source : new TextDecoder().decode(item.source);
      for (const match of css.matchAll(/url\(\s*["']?([^"')\s]+)["']?\s*\)/g)) {
        const url = match[1].split(/[?#]/, 1)[0];
        if (url.startsWith("data:") || /^(?:https?:)?\/\//i.test(url)) continue;
        const asset = Object.keys(bundle).find((name) => url === name || url.endsWith("/" + name) || path.basename(url) === path.basename(name));
        if (asset) visit(asset);
      }
    }
  };
  for (const root of roots) visit(root);
  return [...files].sort().map((fileName) => `./${fileName}`);
}

export function listShellBundleAssets(bundle: Record<string, BundleItem>): string[] {
  return staticBundleAssets(bundle, Object.values(bundle).filter((item) => item.isEntry).map((item) => item.fileName));
}

export function listWorkspaceBundleAssets(bundle: Record<string, BundleItem>): string[] {
  // Shared dynamic chunks need not have a facade module in Rollup.
  const app = Object.values(bundle).find(item =>
    [item.facadeModuleId, ...(item.moduleIds ?? [])].some(id =>
      id?.replaceAll("\\", "/").endsWith("/src/App.tsx")));
  if (!app) throw new Error("App entry chunk missing from build");
  const shell = new Set(listShellBundleAssets(bundle));
  // The worker already caches fonts on use. KaTeX includes three formats per
  // family, and none of them is needed to boot the workspace.
  // Keep lazy editors, side panels, task views and the session reader available offline after login.
  // Precache their dependency closure without executing it at app startup.
  const deferredViews = Object.values(bundle).filter(item => item.moduleIds?.some(id =>
    /\/src\/components\/(editor\/CodeTextEditor|task\/(?:WorkflowCanvas|TaskBoardView|WorkflowDraftEditor)|app\/(?:FileTreePanel|SessionSheet)|session\/SessionViewer)\.tsx$/.test(id.replaceAll("\\", "/"))));
  return staticBundleAssets(bundle, [app.fileName, ...deferredViews.map(item => item.fileName)]).filter(url =>
    !shell.has(url) && !/\.(?:woff2?|ttf|otf)$/i.test(url));
}
