import assert from "node:assert";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

// Windows 通用包目录更新契约（G-ZO）：
// - mindfs-updater.ps1 / install-first.ps1 纯 ASCII（Windows 按 ANSI 代码页读 .ps1）；
// - 版本号、哈希、节点名一律来自 current.json，脚本正文零硬编码；
// - 三模式（Update / -VerifyOnly / -Rollback）与自动回滚结构在位；
// - 停止只走 schtasks /end、替换先删后搬再验 Leaf、端口从进程实读：
//   这三条是 deploy-win.sh 在 pc/hasee 上实测踩出来的不变式，搬家不能丢。

const root = path.resolve(fileURLToPath(import.meta.url), "../../..");
const read = (p) => fs.readFileSync(path.join(root, p), "utf8");
const readBytes = (p) => fs.readFileSync(path.join(root, p));

const UPDATER = "scripts/win/mindfs-updater.ps1";
const FIRST = "scripts/win/install-first.ps1";
const TEMPLATE = "scripts/win/current.json.template";
const BUILDER = "scripts/windows-package-build.sh";

test("windows package scripts are ASCII only", () => {
  for (const file of [UPDATER, FIRST]) {
    const bytes = readBytes(file);
    const bad = [...bytes].findIndex((b) => b > 0x7f);
    assert.equal(bad, -1, `${file} must stay pure ASCII (first non-ASCII byte at ${bad})`);
  }
});

test("updater exposes the three modes", () => {
  const ps1 = read(UPDATER);
  for (const needle of ["[switch]$VerifyOnly", "[switch]$Rollback", "function Invoke-Update", "function Invoke-VerifyOnly", "function Invoke-Rollback"]) {
    assert.ok(ps1.includes(needle), `updater missing mode: ${needle}`);
  }
});

test("updater reads everything from the manifest", () => {
  const ps1 = read(UPDATER);
  assert.ok(ps1.includes("Get-Content -LiteralPath $ManifestPath -Raw"), "manifest must be read with -Raw");
  for (const field of ["version", "exe_file", "web_file", "exe_sha256", "web_sha256", "live_exe_sha256"]) {
    assert.ok(ps1.includes(field), `updater must consume manifest field ${field}`);
  }
  // 零硬编码：版本号形如 v37 / v0.x、64 位十六进制哈希、节点专属目录拼写都不许进正文。
  assert.ok(!/v\d+\.\d+|v\d{2}\b/.test(ps1), "updater must not hardcode a version");
  assert.ok(!/[0-9a-f]{64}/.test(ps1), "updater must not hardcode a sha256");
  assert.ok(!ps1.includes("Programs\\MindFS\\bin") && !ps1.includes(":7331") && !ps1.includes(":7332"),
    "updater must not hardcode node-specific paths or ports");
});

test("updater guards manifest paths against escaping the package root", () => {
  const ps1 = read(UPDATER);
  assert.ok(ps1.includes("function Resolve-InPackage"), "package path resolver missing");
  assert.ok(ps1.includes("StartsWith"), "resolver must compare against the package root");
  assert.ok(ps1.includes("escapes the package root"), "escape must be a hard error");
});

test("updater stops only via schtasks and matches holders by path", () => {
  const ps1 = read(UPDATER);
  assert.ok(ps1.includes("schtasks.exe /end"), "stop must go through schtasks /end");
  assert.ok(ps1.includes("$_.Path -eq $ExePath"), "holders must be matched by exact path");
  assert.ok(!ps1.includes("taskkill"), "must not taskkill across sessions");
});

test("updater replaces exe delete-then-move and proves a file landed", () => {
  const ps1 = read(UPDATER);
  const delAt = ps1.indexOf("Remove-Item -Force -LiteralPath $Dest");
  const moveAt = ps1.indexOf("Move-Item -LiteralPath $staging -Destination $Dest -Force");
  assert.ok(delAt > 0 && moveAt > delAt, "delete must come before move");
  // 落地证明要在 Move-Item 之后（同串在删除分支的 elseif 里还会出现一次）。
  const leafAt = ps1.indexOf("Test-Path -LiteralPath $Dest -PathType Leaf", moveAt);
  assert.ok(leafAt > moveAt, "landed file must be proven with Test-Path -Leaf");
});

test("updater backs up before replacing and rolls back on failure", () => {
  const ps1 = read(UPDATER);
  assert.ok(ps1.includes("function Backup-Live"), "timestamped backup missing");
  assert.ok(ps1.includes("rolling back"), "failure path must roll back explicitly");
  assert.ok(ps1.includes("Restore-Backup $backupDir $layout"), "rollback must restore the backup taken this run");
});

test("updater reads listening ports from the live process", () => {
  const ps1 = read(UPDATER);
  assert.ok(ps1.includes("Get-NetTCPConnection -State Listen"), "ports must be read from the process");
  assert.ok(!/127\.0\.0\.1:(7331|7332)/.test(ps1), "health port must not be hardcoded");
});

test("updater never trusts --version stdout", () => {
  const ps1 = read(UPDATER);
  // 注释里可以警告不要用 --version，但可执行行里不许真去调它。
  const code = ps1.split("\n").filter((l) => !l.trimStart().startsWith("#")).join("\n");
  assert.ok(!code.includes("--version"), "GUI-subsystem stdout must not be used as the install proof");
  assert.ok(ps1.includes("Get-FileHash"), "install proof must be the byte hash");
});

test("install-first reads InstallDir from the registry and self-checks", () => {
  const ps1 = read(FIRST);
  assert.ok(ps1.includes("HKCU:\\Software\\MindFS"), "must read the installer's registry key");
  assert.ok(ps1.includes("-VerifyOnly"), "must self-check with the updater");
  assert.ok(ps1.includes("placeholder"), "seed manifest must be labelled as placeholder");
  assert.ok(!ps1.includes("Set-Content") && !ps1.includes("Out-File"), "must not rewrite the manifest textually");
});

test("manifest template carries all updater fields with placeholder hashes", () => {
  const raw = read(TEMPLATE);
  const m = JSON.parse(raw);
  for (const field of ["version", "exe_file", "web_file", "exe_sha256", "web_sha256", "live_exe_sha256"]) {
    assert.ok(field in m, `template missing field ${field}`);
  }
  assert.equal(m.exe_sha256, "0".repeat(64), "seed hashes must be inert placeholders");
  assert.ok(m.exe_file.startsWith("packages/"), "exe_file must be package-relative");
});

test("package builder generates the manifest from build artifacts", () => {
  const sh = read(BUILDER);
  assert.ok(sh.includes("sha256sum"), "builder must hash the artifacts it packages");
  assert.ok(sh.includes("live_exe_sha256"), "builder must stamp the expected live hash");
  assert.ok(sh.includes("python3"), "JSON emission belongs to python3, not bash string glue");
  assert.ok(sh.includes("mindfs-updater.ps1"), "builder output must point at the resident updater");
});

test("deploy-win.sh defaults to the package channel with a legacy fallback", () => {
  const sh = read("scripts/deploy-win.sh");
  assert.ok(sh.includes("MINDFS_WIN_PACKAGE"), "package channel must be switchable");
  // ssh 触发串形如 -File "...mindfs-updater.ps1" -PackageRoot "..."（引号夹在中间），
  // 分开钉文件名与参数，避免格式一改就假红。
  assert.ok(sh.includes("mindfs-updater.ps1") && sh.includes("-PackageRoot"), "default channel must trigger the resident updater");
  assert.ok(sh.includes("-VerifyOnly"), "default channel must reconcile with -VerifyOnly");
  assert.ok(sh.includes("MINDFS_WIN_LEGACY"), "legacy inline replacement must remain as fallback");
});

// 部署脚本不能把「触发成功」当成「服务在跑」：\mindfs 的 MultipleInstancesPolicy
// 是 IgnoreNew，上一个实例未退出时 `schtasks /run` 被静默吞掉、退出码仍是 0。
// 哈希一致只证明字节装对，所以包通道也必须回头实读进程与端口。
test("deploy-win.sh confirms the service is running, not just the exit code", () => {
  const sh = read("scripts/deploy-win.sh");
  assert.ok(sh.includes("win_wait_pid()"), "both channels must poll the real process");
  assert.ok(sh.includes("win_probe_health()"), "both channels must probe the real listening port");
  const pkg = sh.slice(sh.indexOf("MINDFS_WIN_LEGACY"), sh.indexOf("# ── 旧内联替换通道"));
  assert.ok(pkg.includes("win_wait_pid"), "package channel must confirm the process");
  assert.ok(pkg.includes("win_probe_health"), "package channel must confirm health");
  assert.ok(pkg.includes("未确认在跑"), "unconfirmed start must be reported as unconfirmed");
});

test("both Windows deployment paths restore the interactive shell separately from the service", () => {
  const sh = read("scripts/deploy-win.sh");
  const split = sh.indexOf("# ── 旧内联替换通道");
  for (const channel of [sh.slice(sh.indexOf('pkg_pid="$(win_wait_pid)"'), split), sh.slice(split)]) {
    assert.match(channel, /win_probe_health\s+win_restore_tray/);
  }
  const poll = sh.slice(sh.indexOf("win_wait_pid()"), sh.indexOf("win_listening_ports()"));
  assert.match(poll, /SessionId -eq 0/);
  assert.match(poll, /OwningProcess/);
  const tray = sh.slice(sh.indexOf("win_restore_tray()"), sh.indexOf('step "解析'));
  for (const check of ["--register-tray", "/tn mindfs-tray", "SessionId -gt 0", "msedgewebview2.exe", "ParentProcessId", "未确认"]) {
    assert.ok(tray.includes(check), check);
  }
  assert.ok(read("scripts/win/mindfs-updater.ps1").includes("/tn mindfs-tray"), "rollback must also restore tray");
});
