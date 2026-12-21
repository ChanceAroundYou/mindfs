import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, test } from "vitest";

// 内网镜像发布（G-ZZ）：`make mirror` 的最后一步。镜像目录形状必须与 GitHub 发布
// 同形，否则节点按约定合成的产物名会 404，而故障要到某台节点下载时才暴露。
// 这里真跑脚本而不是读文本：形状错了只有跑起来才看得见。

const root = path.resolve(fileURLToPath(import.meta.url), "../../..");
const SCRIPT = path.join(root, "scripts/publish-mirror.sh");
const TAG = "v9.9.9";
const createdDirs = [];

afterEach(() => {
  for (const dir of createdDirs.splice(0)) {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

function makeFixture(tag) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "mindfs-mirror-"));
  createdDirs.push(dir);
  fs.writeFileSync(
    path.join(dir, "release-notes.md"),
    `# MindFS ${tag} probe\n\nnotes body\n\n# MindFS v0.0.1 old\n`,
  );
  const dist = path.join(dir, "dist");
  fs.mkdirSync(dist);
  fs.writeFileSync(path.join(dist, `mindfs_${tag}_manifest.json`), "{}");
  fs.writeFileSync(path.join(dist, `mindfs_${tag}_windows_amd64-setup.exe`), "exe");
  fs.writeFileSync(path.join(dist, `mindfs_${tag}_linux_amd64.tar.gz`), "tar");
  // 非产物文件不该被推上去
  fs.writeFileSync(path.join(dist, `release-notes-${tag}.md`), "notes");
  fs.mkdirSync(path.join(dist, "nsis-payload"));
  return { dir, dist, mirror: path.join(dir, "mirror") };
}

// 脚本从 cwd 读 release-notes.md，所以 cwd 就是夹具目录——版本指针来自它，不是仓库那份。
function run(fx, args) {
  return execFileSync("bash", [SCRIPT, ...args], { cwd: fx.dir, encoding: "utf8" });
}

test("mirror layout matches the paths the node synthesizes", () => {
  const fx = makeFixture(TAG);
  const out = run(fx, [TAG, fx.mirror, fx.dist]);

  const rawNotes = path.join(fx.mirror, "raw/release-notes.md");
  assert.ok(fs.existsSync(rawNotes), "缺 raw/release-notes.md：版本指针没落");
  assert.match(fs.readFileSync(rawNotes, "utf8"), new RegExp(`^# MindFS ${TAG.replace(".", "\\.")}`));

  const rel = path.join(fx.mirror, "rel/releases/download", TAG);
  const names = fs.readdirSync(rel).sort();
  assert.deepEqual(names, [
    `mindfs_${TAG}_linux_amd64.tar.gz`,
    `mindfs_${TAG}_manifest.json`,
    `mindfs_${TAG}_windows_amd64-setup.exe`,
  ]);
  assert.ok(out.includes("已发布"), "成功时必须明说发到哪儿");
});

test("version pointer mismatch refuses to publish", () => {
  // release-notes.md 首行与 TAG 不一致 = 把所有节点推向错误的「最新」版本。
  const fx = makeFixture("v8.8.8");
  assert.throws(() => run(fx, [TAG, fx.mirror, fx.dist]), /不一致/);
  assert.ok(!fs.existsSync(path.join(fx.mirror, "raw/release-notes.md")));
});

test("missing signed manifest refuses to publish", () => {
  const fx = makeFixture(TAG);
  fs.rmSync(path.join(fx.dist, `mindfs_${TAG}_manifest.json`));
  assert.throws(() => run(fx, [TAG, fx.mirror, fx.dist]), /manifest/);
});

test("published versions accumulate so rollback still finds artifacts", () => {
  const fx = makeFixture(TAG);
  run(fx, [TAG, fx.mirror, fx.dist]);
  const older = makeFixture("v9.9.8");
  // 同一个镜像根，推第二个版本
  fs.writeFileSync(path.join(fx.dir, "release-notes.md"), `# MindFS v9.9.8 probe\n`);
  fs.writeFileSync(path.join(older.dist, "mindfs_v9.9.8_manifest.json"), "{}");
  run(fx, ["v9.9.8", fx.mirror, older.dist]);

  const base = path.join(fx.mirror, "rel/releases/download");
  assert.deepEqual(fs.readdirSync(base).sort(), ["v9.9.8", TAG]);
  // 指针跟着最后一次发布走
  assert.match(fs.readFileSync(path.join(fx.mirror, "raw/release-notes.md"), "utf8"), /^# MindFS v9\.9\.8/);
});