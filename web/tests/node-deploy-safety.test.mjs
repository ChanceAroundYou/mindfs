import assert from "node:assert";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

// Linux 节点（pc-wsl / fn）部署的安全契约（G-ZX）：
// 这两台原先 `install` 直接盖掉 ~/.local/bin/mindfs，装坏只能回到上个 tag 重新构建；
// 对账又只看 `--version`（编译期 ldflag，只证明「自认为 vX」，不证明落盘字节）。
// 安全逻辑抽到 scripts/deploy-node-lib.sh 由两脚本共用，避免两份漂移。

const root = path.resolve(fileURLToPath(import.meta.url), "../../..");
const read = (p) => fs.readFileSync(path.join(root, p), "utf8");

const LIB = "scripts/deploy-node-lib.sh";
const WSL = "scripts/deploy-wsl.sh";
const FN = "scripts/deploy-fn.sh";

test("shared node lib provides backup, rollback, byte verify and health", () => {
  const lib = read(LIB);
  for (const fn of ["node_backup()", "node_rollback()", "node_verify_bytes()", "node_health()"]) {
    assert.ok(lib.includes(fn), `lib missing ${fn}`);
  }
});

test("both deploy scripts source the shared lib instead of duplicating it", () => {
  for (const file of [WSL, FN]) {
    const sh = read(file);
    assert.ok(sh.includes('scripts/deploy-node-lib.sh'), `${file} must source the shared lib`);
    assert.ok(sh.includes('"--rollback"'), `${file} must expose a --rollback verb`);
  }
});

test("backup happens before the install overwrites the binary", () => {
  for (const file of [WSL, FN]) {
    const sh = read(file);
    const backupAt = sh.indexOf("node_backup");
    const installAt = sh.indexOf("install -m 0755");
    assert.ok(backupAt > 0 && installAt > 0, `${file} must back up and install`);
    assert.ok(backupAt < installAt, `${file} must back up before installing`);
  }
});

test("byte reconciliation replaces the version-string-only check", () => {
  for (const file of [WSL, FN]) {
    const sh = read(file);
    assert.ok(sh.includes("node_verify_bytes"), `${file} must compare sha256 of the landed bytes`);
    assert.ok(sh.includes("sha256sum"), `${file} must hash the local artifact too`);
    // --version 仍保留作辅助，但不再是唯一判据。
    assert.ok(sh.includes("--version"), `${file} keeps --version as a secondary check`);
  }
});

test("health is probed over HTTP, not only systemctl is-active", () => {
  const lib = read(LIB);
  assert.ok(lib.includes("/mindfs/health"), "health probe must hit the prefixed HTTP health endpoint");
  // fn 的家目录在晚挂载卷上，user 单元 enabled but inactive 时由系统级 mindfs-ensure
  // 兜底；is-active 探的不是在跑的那个进程，所以 /health 失败只报警不改判。
  for (const file of [WSL, FN]) {
    const sh = read(file);
    assert.ok(sh.includes("node_health"), `${file} must run the health probe`);
  }
  assert.ok(!read(LIB).includes("systemctl --user is-active"), "lib must not gate on is-active alone");
});

test("remote snippets keep $HOME for the remote shell to expand", () => {
  const lib = read(LIB);
  // 未转义的 $HOME 会在本机展开成部署者的家目录，节点上就装到了别人的路径。
  assert.ok(lib.includes("\\$HOME"), "remote heredocs must escape $HOME");
  assert.ok(!/[^\\]\$HOME/.test(lib), "unescaped $HOME would expand locally");
});

test("windows package root is derived, not a fixed drive path", () => {
  const updater = read("scripts/win/mindfs-updater.ps1");
  const first = read("scripts/win/install-first.ps1");
  for (const [file, ps1] of [["updater", updater], ["install-first", first]]) {
    assert.ok(ps1.includes("LOCALAPPDATA"), `${file} must derive the package root from LOCALAPPDATA`);
    assert.ok(!/[A-Z]:\\AI/.test(ps1), `${file} must not hardcode a drive-letter package root`);
  }
  const sh = read("scripts/deploy-win.sh");
  assert.ok(sh.includes("LOCALAPPDATA"), "deploy-win must resolve the package root on the node");
  assert.ok(!/D:\\AI/.test(sh), "deploy-win must not probe or hardcode D:\\AI");
});
