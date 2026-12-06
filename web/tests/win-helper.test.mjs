import assert from "node:assert";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

// Windows 边控端辅助脚本与部署脚本契约（G-AL / G-WH）：
// - codex-switch 只通过本地 API 切换，复用服务端的校验/回滚/进程重启；
// - 脚本必须是纯 ASCII（Windows PowerShell 按 ANSI 代码页读 .ps1，非 ASCII 会吃掉换行）；
// - deploy-win.sh 负责把脚本装进 bin 目录并幂等注册用户 PATH；
// - Windows 二进制是 windowsgui 子系统，不能用 `mindfs ...` 的 stdout 做判断。
//
// deploy-win.sh 由 pc 与 hasee 共用，所以这里另钉一条：**脚本里不许出现任何节点
// 专属常量**。2026-12-07 之前它叫 deploy-pcwin.sh，把 pc 的用户目录与 7331 都写死了：
// hasee 的用户目录是另一个名字（还带中文），根本装不上；pc 的计划任务又带着
// `--addr 0.0.0.0:7332`，健康检查每次都探错端口、打出假的「首页 unreachable」。

const root = path.resolve(fileURLToPath(import.meta.url), "../../..");
const read = (p) => fs.readFileSync(path.join(root, p), "utf8");
const readBytes = (p) => fs.readFileSync(path.join(root, p));

const DEPLOY = "scripts/deploy-win.sh";
const WINDOWS_NODES = ["pc", "hasee"];

test("windows helper scripts are ASCII only", () => {
  for (const file of [
    "scripts/win/codex-switch.ps1",
    "scripts/win/codex-switch.cmd",
    "scripts/win/register-user-path.ps1",
  ]) {
    const bytes = readBytes(file);
    const bad = [...bytes].findIndex((b) => b > 0x7f);
    assert.equal(bad, -1, `${file} must stay pure ASCII (first non-ASCII byte at ${bad})`);
  }
});

test("codex-switch switches through the local API", () => {
  const ps1 = read("scripts/win/codex-switch.ps1");
  assert.ok(ps1.includes("/api/agent-config/switch"), "must POST to the switch endpoint");
  assert.ok(ps1.includes('"shared:codex-default"'), "default target id");
  assert.ok(ps1.includes('"shared:codex-llmux"'), "llmux target id");
  assert.ok(ps1.includes('Invoke-RestMethod -Method Post'), "switch must be an HTTP POST");
  assert.ok(ps1.includes('"status"'), "status action");
  // 状态展示只读文件/API；不要把 GUI 子系统的 stdout 当作可捕获输出。
  assert.ok(!ps1.includes("agents-config-sync --check-runtime"), "must not rely on GUI-subsystem CLI stdout");
  // 凭据只判断存在性，绝不读取或打印值。
  assert.ok(
    ps1.includes('[Environment]::GetEnvironmentVariable("LLMUX_API_KEY", "User")'),
    "checks LLMUX_API_KEY presence only",
  );
  assert.ok(!ps1.includes("LLMUX_API_KEY)"), "must not echo the key value");
});

test("codex-switch.cmd calls the PowerShell script next to it", () => {
  const cmd = read("scripts/win/codex-switch.cmd");
  assert.ok(cmd.includes("%~dp0codex-switch.ps1"), "cmd shim must resolve the script beside itself");
});

test("register-user-path accepts the resolved bin dir instead of guessing it", () => {
  const ps1 = read("scripts/win/register-user-path.ps1");
  assert.ok(ps1.includes('GetEnvironmentVariable("Path", "User")'), "reads the user PATH");
  assert.ok(ps1.includes('SetEnvironmentVariable("Path", $next, "User")'), "writes the user PATH");
  assert.ok(ps1.includes("already present"), "must be idempotent");
  assert.ok(ps1.includes("Programs\\mindfs\\bin"), "default target is the mindfs bin directory");
  // pc 装在 ...\Programs\MindFS，hasee 是 ...\Programs\mindfs：调用方知道自己那份，
  // 所以脚本必须收参数，不能只靠 LOCALAPPDATA 拼第三种拼法。
  assert.match(ps1, /param\([\s\S]*?\[string\]\$BinDir/, "must take -BinDir from the caller");
  assert.ok(ps1.includes("if (-not $BinDir)"), "the LOCALAPPDATA default must stay as a fallback");
});

test("deploy-win installs the helpers and registers the user PATH", () => {
  const deploy = read(DEPLOY);
  assert.ok(deploy.includes("scripts/win/"), `deploy must source helpers from scripts/win/`);
  for (const helper of ["codex-switch.ps1", "codex-switch.cmd", "register-user-path.ps1"]) {
    assert.ok(deploy.includes(helper), `deploy must push ${helper}`);
  }
  // -File 而不是 `-Command -`：后者在 Windows PowerShell 5.1 上对 stdin 静默不执行。
  assert.ok(
    deploy.includes("-ExecutionPolicy Bypass -File"),
    "PATH registration must run with -File (stdin -Command - is silently ignored on Windows PowerShell 5.1)",
  );
  assert.ok(!/-ExecutionPolicy Bypass -Command/.test(deploy), "do not drive PowerShell through `-Command`");
  assert.ok(deploy.includes("-BinDir"), "the resolved bin dir must be passed to the PATH helper");
});

test("deploy-win stops every process locking the target exe before replacing it", () => {
  const deploy = read(DEPLOY);
  const install = deploy.slice(
    deploy.indexOf('step "$NODE 安装"'),
    deploy.indexOf('step "$NODE 辅助脚本与 PATH"'),
  );
  assert.ok(install.length > 0, "install step markers moved — update this test");
  assert.match(install, /Get-Process -Name mindfs/, "must enumerate processes by name");
  assert.match(install, /Stop-Process -Id/, "must stop the Session 1 tray instance too");
  assert.match(install, /ps_run /, "multiline PowerShell must go through -EncodedCommand");
  assert.match(install, /Remove-Item[^\n]*-ErrorAction Stop/, "delete failure must be loud");
  assert.match(install, /Stop-Process[\s\S]*Move-Item/, "all holders must be stopped before the binary is replaced");
});

// 共用的前提：脚本里不能有任何只对某一台成立的常量。
test("deploy-win carries no per-node constants", () => {
  const deploy = read(DEPLOY);
  // 只看代码：整行注释里会写到旧脚本写死过什么，那正是要留档的东西，不是常量。
  const code = deploy
    .split("\n")
    .filter((line) => !/^\s*#/.test(line))
    .join("\n");
  // 用户名/家目录写死一台，另一台就装不上。
  assert.ok(!/C:[/\\]+Users[/\\]+(?!Public)[^/\s"']+/.test(code), "no hardcoded Windows profile path");
  // 端口写死一个，另一台的健康检查必然探错。
  assert.ok(!/127\.0\.0\.1:\d{4}/.test(code), "no hardcoded listen port in health probes");
  assert.ok(!/findstr :\d{4}/.test(code), "no hardcoded port in the manual-check hint");
  // `-Command -` 在 Windows PowerShell 5.1 上对 stdin 静默不执行。
  assert.ok(!/-Command\s+-/.test(code), "do not drive PowerShell through the stdin `-Command -` form");
  // 每台节点都必须在节点表里，否则 MINDFS_WIN_NODES 里写进来会静默走错分支。
  for (const node of WINDOWS_NODES) {
    assert.ok(code.includes(`${node})`), `${DEPLOY} 的节点表里没有 ${node}`);
  }
});

// 安装位置从节点自己读：注册表 InstallDir 优先，回落 LOCALAPPDATA。
test("deploy-win resolves the install location from the node", () => {
  const deploy = read(DEPLOY);
  assert.ok(deploy.includes("HKCU:\\Software\\MindFS"), "must read the installer's InstallDir");
  assert.ok(deploy.includes("LOCALAPPDATA"), "must keep a fallback when the key is absent");
  assert.ok(deploy.includes("INSTALL_SOURCE"), "must report which source won (registry vs fallback)");
  // 节点没装过就别往下走：后面每一步都会以更难懂的方式失败。
  assert.match(deploy, /EXE_EXISTS/, "must refuse to deploy onto a node that was never installed");
});

// 端口从进程实读，而不是从节点表或 config 猜。
test("deploy-win discovers the listening port from the running process", () => {
  const deploy = read(DEPLOY);
  assert.match(deploy, /Get-NetTCPConnection[\s\S]*-State Listen/, "must enumerate the process's listeners");
  // 计划任务自带 --addr 时 flag 优先于 config，只换 exe 改不了注册 —— 必须说出来。
  assert.match(deploy, /--addr/, "must warn when the scheduled task still pins --addr");
  assert.match(deploy, /未确认在跑/, "must not claim a restart it could not observe");
});

// mindfs 除服务端口外还监听一个回环内部端口（实测 hasee 的 127.0.0.1:56533，随重启变），
// 它不回 /health。逐个端口打 unreachable 会让日志看起来像服务半死。
test("deploy-win does not report internal listeners as unreachable once one port answers", () => {
  const deploy = read(DEPLOY);
  const probe = deploy.slice(
    deploy.indexOf("Get-NetTCPConnection"),
    deploy.indexOf("旧安装的计划任务 XML"),
  );
  assert.ok(probe.length > 0, "port probe markers moved — update this test");
  assert.ok(probe.includes("另有内部端口"), "non-answering ports must be collapsed into one note");
  // 只有「一个都没通」时才逐条列出，那种情况才需要每个端口的细节。
  assert.match(probe, /health 未响应[\s\S]*都没回/, "per-port detail only in the total-failure branch");
});