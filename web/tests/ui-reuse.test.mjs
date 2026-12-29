import { test } from "vitest";
import { execFileSync } from "node:child_process";
import { WEB_ROOT } from "./source-map.mjs";

test("禁止跨文件复制长函数、内联样式或 SVG 路径", () => {
  execFileSync(process.execPath, ["scripts/audit-ui.mjs"], { cwd: WEB_ROOT, stdio: "inherit" });
}, 60000);
