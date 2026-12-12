// 「关于」页的「最新」判定：节点之间按完整构建比较，而不是各自与发布 tag 比。
//
// 背景（2026-12-12 实测）：pc 跑 0.5.7-4000-314-gcff8486f，hasee 跑
// 0.5.7-4000-287-gf1d8f8e0，两个 edge 内容不同，却都显示「已是最新」。
// 根因是发布身份比较（versionParts）会剥掉 git describe 的 -<提交数>-g<hash>，
// 同一 tag 下的两个本机构建因此都等于发布版 v0.5.7-4000。发布通道用这条公式
// 是对的，节点间「谁最新」必须另用完整构建比较。
import assert from "node:assert/strict";
import { test } from "vitest";

import {
  compareBuildVersions,
  isNewerVersion,
  resolveBuildDrift,
} from "../src/services/update/appVersion.ts";

const PC = "0.5.7-4000-314-gcff8486f";
const HASEE = "0.5.7-4000-287-gf1d8f8e0";

test("发布身份仍按 tag 比较，不受 git describe 后缀影响", () => {
  // 发布通道语义不变：两者都等于发布版 0.5.7-4000，没有新发布可装。
  assert.equal(isNewerVersion("0.5.7-4000", PC), false);
  assert.equal(isNewerVersion("0.5.7-4000", HASEE), false);
  assert.equal(isNewerVersion("0.5.7-4000", "0.5.7-3999-1-gabc123"), true);
});

test("完整构建比较能区分同一 tag 下的不同提交数", () => {
  assert.equal(compareBuildVersions(PC, HASEE), 1);
  assert.equal(compareBuildVersions(HASEE, PC), -1);
  assert.equal(compareBuildVersions(PC, PC), 0);
  // 构建数先于提交数：v0.5.7-4000-* 比 v0.5.7-3000-9999-* 新。
  assert.equal(compareBuildVersions("v0.5.7-4000-1-gabc", "v0.5.7-3000-9999-gdef"), 1);
});

test("同 tag 的两个 edge 只能有一个是最新，落后的标出最新构建", () => {
  const fleet = [PC, HASEE];
  assert.deepEqual(resolveBuildDrift(PC, fleet), { drift: "current", newest: PC });
  assert.deepEqual(resolveBuildDrift(HASEE, fleet), { drift: "behind", newest: PC });
});

test("版本相同就是同一个构建，不能误报落后", () => {
  const fleet = [PC, PC];
  assert.equal(resolveBuildDrift(PC, fleet).drift, "current");
});

test("不同 tag 按 semver 排序，提交数只在同 tag 内参与比较", () => {
  const fleet = ["v0.5.8-1-gabc999", PC];
  assert.equal(resolveBuildDrift(PC, fleet).drift, "behind");
  assert.equal(resolveBuildDrift("v0.5.8-1-gabc999", fleet).drift, "current");
});

test("同提交数但不同哈希无法排序，按版本不一致处理", () => {
  const left = "0.5.7-4000-314-gaaaaaaa";
  const right = "0.5.7-4000-314-gbbbbbbb";
  assert.equal(compareBuildVersions(left, right), null);
  assert.equal(resolveBuildDrift(left, [left, right]).drift, "diverged");
  assert.equal(resolveBuildDrift(right, [left, right]).drift, "diverged");
});

test("含未提交修改的构建不参与「已是最新」判定", () => {
  const dirty = "0.5.7-4000-314-gcff8486f-dirty";
  assert.equal(resolveBuildDrift(dirty, [dirty]).drift, "unknown");
  assert.equal(resolveBuildDrift(dirty, [dirty, PC]).drift, "diverged");
});

test("无法解析的版本没有结论", () => {
  assert.equal(compareBuildVersions("dev", PC), null);
  assert.equal(resolveBuildDrift("dev", [PC, "dev"]).drift, "unknown");
  assert.equal(resolveBuildDrift("", [PC]).drift, "unknown");
});
