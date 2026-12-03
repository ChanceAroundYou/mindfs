import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

import {
  SHELL_RELOAD_STORAGE_KEY,
  currentShellBundleName,
  shouldReloadForShellStamp,
} from "../src/services/platform/shellUpdate.ts";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

function memoryStorage() {
  const values = new Map();
  return {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
  };
}

test("构建戳变化才重载，同一个目标戳只尝试一次", () => {
  const storage = memoryStorage();
  assert.equal(shouldReloadForShellStamp("old", "old", storage), false);
  assert.equal(shouldReloadForShellStamp("", "new", storage), false, "旧服务端没有戳时不动作");
  assert.equal(shouldReloadForShellStamp("old", "", storage), false);
  assert.equal(shouldReloadForShellStamp("old", "new", storage), true);
  assert.equal(storage.getItem(SHELL_RELOAD_STORAGE_KEY), "new");
  assert.equal(shouldReloadForShellStamp("old", "new", storage), false, "同一目标戳不能反复刷新");
  assert.equal(shouldReloadForShellStamp("old", "newer", storage), true);
});

test("storage 不可用时宁可不重载，避免失去防循环手段", () => {
  assert.equal(shouldReloadForShellStamp("old", "new", null), false);
  const broken = {
    getItem: () => {
      throw new Error("denied");
    },
    setItem: () => {
      throw new Error("denied");
    },
  };
  assert.equal(shouldReloadForShellStamp("old", "new", broken), false);
});

test("界面版本行展示当前入口 bundle 名", () => {
  const doc = {
    baseURI: "https://home.xiaokubao.space/mindfs/",
    querySelector: () => ({ src: "https://home.xiaokubao.space/mindfs/assets/index-BeCP5qwp.js" }),
  };
  assert.equal(currentShellBundleName(doc), "index-BeCP5qwp.js");
  assert.equal(
    currentShellBundleName({ baseURI: "https://x/", querySelector: () => null }),
    "",
  );
});

test("构建戳同时进 HTML meta 与 JS，页面回归/联网时检查后端戳", () => {
  const vite = read("../vite.config.ts");
  const html = read("../index.html");
  const main = read("../src/main.tsx");
  const about = read("../src/components/file/FileTreeAboutDialog.tsx");
  const hook = read("../src/hooks/useShellRefresh.ts");
  const server = read("../../server/internal/api/http_frontend.go");
  const routes = read("../../server/internal/api/http_routes.go");

  assert.match(html, /name="mindfs-build-stamp" content="<!--MINDFS_BUILD_STAMP-->"/);
  assert.match(vite, /appShellHTMLPlugin\(\{ deployPrefix, buildStamp: buildStampValue \}\)/);
  assert.match(vite, /buildStampPlugin\(buildStampValue\)/);
  assert.match(vite, /\.replace\("<!--MINDFS_BUILD_STAMP-->", buildStamp\)/);

  assert.match(main, /installShellUpdateGuard\(\)/);
  assert.match(hook, /currentShellBundleName/);
  assert.match(hook, /forceRefreshShell/);
  assert.match(about, /useShellRefresh\(\)/);
  assert.match(about, /clientUpdate\.forceRefresh/);
  assert.match(about, /clientUpdate\.shellVersion/);

  assert.match(server, /handleShellVersion/);
  assert.match(server, /shellBuildStampPattern/);
  assert.match(server, /"manifest\.webmanifest", "manifest-light\.webmanifest"/);
  assert.match(routes, /\/api\/app\/shell-version/);
});