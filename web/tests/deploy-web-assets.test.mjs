import assert from "node:assert";
import fs from "./source-map-fs.mjs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";

test("deploy-web-assets", async () => {
// 部署脚本的 web 资产不变量（G-AL）。这些是 shell 里的约定 —— 没有编译器、没有类型系统
// 看着它们，而它们跑在远端，坏了要等用户在开着页面的浏览器里撞上才算发现。
//
// 每条对应一个真实发生过的坏法：
//   1 `rm -rf` web 目录      → 部署前就打开的标签页懒加载旧 chunk 时 404（73db73e 修的就是这个）
//   2 按龄清理的 TTL 两处不一致 → 改了一处忘了另一处，要么删太快要么永远不删
//   3 WSL 端重新编译/拉源码  → 两边版本号漂移（2026-10-06 起 WSL 只收产物）
//   4 WSL 端收 web/dist      → 纯 worker 不服务前端，多推的几 MB 是纯负担（2026-10-07 起不再推）
//   5 add 白名单漏根级文档   → 改了 AGENTS.md 跑 ship 后没被提交，工作区留脏、版本号挂 -dirty





const root = path.resolve(fileURLToPath(import.meta.url), "../../..");
const read = (p) => fs.readFileSync(path.join(root, p), "utf8");

const deploy = read("scripts/deploy-all.sh");
const installSh = read("scripts/install.sh");
const makefile = read("Makefile");
// 2026-10-27：worker 部署已从 deploy-all.sh 拆成独立脚本（62f88294），远端脚本段
// 不在 deploy-all.sh 里了。断言跟着搬家 —— 只改「去哪儿找」，不改判据本身。
const workerScripts = [
  ["scripts/deploy-wsl.sh", "WSL", read("scripts/deploy-wsl.sh")],
  ["scripts/deploy-fn.sh", "fn", read("scripts/deploy-fn.sh")],
];

assert.match(deploy, /cd web && npm test/, "deploy-all must call the unified Vitest test suite");

// 1) 装 web 资源时不得整目录删除。
//    注意 uninstall 路径下的 `rm -rf "$share_dir"` 是合法的 —— 它删的是 share/mindfs，不是 web/，
//    所以这里只匹配以 web 结尾的目标。
for (const [name, src] of [["scripts/deploy-all.sh", deploy], ["scripts/install.sh", installSh]]) {
  for (const line of src.split("\n")) {
    const t = line.trim();
    if (t.startsWith("#") || !t.includes("rm -rf")) continue;
    assert.ok(
      !/rm\s+-rf\s+\S*\/web\/?\s*("|'|$)/.test(t),
      `${name} 用 rm -rf 删掉了 web 目录（哈希资源 immutable，会让已打开的页面懒加载 404）：${t}`,
    );
  }
}

// 覆盖复制 + 按龄清理的组合必须都在（只剩本机这一份 —— WSL 是纯 worker，不再装 web）。
assert.doesNotMatch(deploy, /cp -R ~\/\$STAGE\/dist/, "deploy-all.sh 不该再往 WSL 复制 dist（worker 不服务前端）");
assert.doesNotMatch(deploy, /-C "\$ROOT\/web" dist/, "deploy-all.sh 的 tar 不该再带上 web/dist（worker 不服务前端）");
assert.ok(/cp -R "\$\(WEB_DIR\)\/dist\/\." /.test(makefile), "Makefile install 应覆盖复制 dist（结尾 /. 防 web/dist 嵌套）");
assert.ok(/cp -r "\$\{PKG_DIR\}\/web\/\." /.test(installSh), "install.sh 应覆盖复制 web");

// 2) TTL 三处必须一致：Makefile 是带名字的变量，install.sh 是字面量，install.go 是 Go 常量
//    —— 字面量正是会漂的那个。deploy-all.sh 不再参与：它不再往 WSL 装 web 资源
//    （2026-10-07 起 WSL 是纯 worker）。
const ttl = makefile.match(/WEB_ASSET_TTL_DAYS \?= (\d+)/)?.[1];
assert.ok(ttl, "Makefile 应定义 WEB_ASSET_TTL_DAYS");
const installGo = read("server/internal/update/install.go");
// 用 -mmin 而不是 -mtime：-mtime 向下取整，`-mtime +1` 实际要到 48 小时才删，
// 「保留 1 天」会静默变成 2 天。两处分钟字面量都必须等于 天数 × 1440。
const ttlMinutes = String(Number(ttl) * 1440);
assert.deepStrictEqual(
  [
    makefile.match(/-mmin \+(\d+) -delete/)?.[1],
    installSh.match(/-mmin \+(\d+) -delete/)?.[1],
    installGo.match(/const webAssetTTLDays = (\d+)/)?.[1],
  ],
  [ttlMinutes, ttlMinutes, ttl],
  `按龄清理的 TTL 不一致（Makefile=${ttl}d 应为 ${ttlMinutes}min）`,
);
// 每隔一次构建都会换掉全部 255 个哈希 chunk（buildStamp 随机，见 web/vite.config.ts），
// 所以保留期直接乘以 构建次数 × 13 MB。14 天实测堆到 14,632 个文件 / 705 MB：
// 浏览器打开的标签页只需要跨一次部署能懒加载到旧 chunk，一天足够，再长就是纯占盘。
assert.ok(Number(ttl) <= 2, `WEB_ASSET_TTL_DAYS=${ttl}d 过长：每次构建都换哈希，保留期直接放大成磁盘占用`);

// 3) worker 只收产物，不在那边编译。
//    deploy-all.sh 里唯一允许的 make build 是本机那次（不经 ssh）；
//    远端脚本段（现在在各 deploy-<node>.sh 的 `ssh … <<REMOTE` 里）内不得出现 make / git pull / npm。
for (const [name, label, src] of workerScripts) {
  const start = src.indexOf("<<REMOTE");
  const remoteBlock = start < 0 ? "" : src.slice(start, src.indexOf("\nREMOTE\n)", start));
  assert.ok(remoteBlock.length > 0, `找不到 ${name} 的远端脚本段`);
  for (const banned of [/\bmake\b/, /git\s+pull/, /\bnpm\b/]) {
    assert.ok(!banned.test(remoteBlock), `${label} 远端脚本段不得编译/拉源码（worker 侧无源码库）：${banned}`);
  }
  assert.ok(remoteBlock.includes("~/.local/bin/mindfs --version"), `${label} 远端脚本应回读版本号供对账`);
  // 版本号对账：推的必须是刚构建的同一个二进制，两边版本逐字相同
  assert.ok(
    /\[\[ "\$remote_version" == "\$VERSION" \]\]/.test(src),
    `${name} 应逐字对账版本号`,
  );
  // 远端只能装产物、不能带 web/dist（纯 worker 不服务前端，多推几 MB 是纯负担）
  assert.doesNotMatch(src, /-C "\$ROOT\/web" dist/, `${name} 的 tar 不该带 web/dist`);
}
assert.ok(
  /deploy-wsl\.sh/.test(deploy) && /deploy-fn\.sh/.test(deploy),
  "deploy-all.sh 应调用拆分后的 worker 部署脚本",
);

// 4) 提交白名单必须覆盖根级文档。`docs/` 只够得到 docs/ 目录，够不到仓库根 ——
//    漏了 AGENTS.md 时改动静默留在工作区，版本号挂上 `-dirty`（2026-10-07 实测）。
//    config.json 刻意不在名单里：它会被本机改 role/端口，提交等于推本地运行配置。
const addCmd = deploy.match(/git add -A --[\s\S]*?2>\/dev\/null/)?.[0] ?? "";
assert.ok(addCmd, "找不到 deploy-all.sh 的 git add 白名单");
for (const f of ["AGENTS.md", "README.md", "README.zh.md", "release-notes.md"]) {
  assert.ok(addCmd.includes(f), `git add 白名单必须含根级文档 ${f}（docs/ 够不到仓库根）`);
}
assert.ok(!addCmd.includes("config.json"), "config.json 不该进白名单（会被本机改 role，提交等于推本地配置）");

// 5) 角色报告的 Windows 探测必须走 curl.exe。pc 的 ssh 默认 shell 是 PowerShell，
//    那里 `curl` 是 Invoke-WebRequest 的别名，-fsS/-m 直接参数绑定失败 ——
//    role 永远取不到是假阴性（2026-12-13 实测，曾被当噪声忽略）。探测命令由调用方
//    传入，函数体不认节点名：加一台 Windows 节点不该改函数（节点专属常量禁令）。
assert.match(
  deploy,
  /report_role "\$win_node" "\$win_host" "7331 7332" edge curl\.exe/,
  "Windows 节点的角色探测必须传 curl.exe（PowerShell 的 curl 别名是假阴性）",
);

console.log("✓ 部署脚本不变量成立：无 rm -rf web、TTL 三处一致(" + ttl + "d)、WSL 只收产物且不收 dist、add 白名单含根级文档、Windows 角色探测走 curl.exe");
});
