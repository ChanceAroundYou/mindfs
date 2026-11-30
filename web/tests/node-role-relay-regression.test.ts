import assert from "node:assert/strict";
import { test } from "vitest";
import { normalizeAndDedup } from "../src/services/net/nodeTableNormalize";

test("节点表保留 role，worker 不吸收同 instanceId 的 edge relay", () => {
  const nodes = normalizeAndDedup([
    {
      id: "wsl-row",
      name: "pc-wsl",
      url: "https://pc.xiaokubao.space/mindfs",
      role: "worker",
      instanceId: "pc",
    },
    {
      id: "pc",
      name: "pc",
      relayUrl: "https://home.xiaokubao.space/mindfs/relay/edge-pc",
      role: "edge",
      instanceId: "pc",
    },
  ]).filter((n) => !n._syntheticSelf);

  assert.equal(nodes.length, 2, "worker 与 edge 必须保留为两行");
  assert.equal(nodes.find((n) => n.id === "wsl-row")?.role, "worker");
  assert.equal(nodes.find((n) => n.id === "wsl-row")?.relayUrl, undefined);
  assert.equal(nodes.find((n) => n.id === "pc")?.role, "edge");
  assert.match(nodes.find((n) => n.id === "pc")?.relayUrl || "", /\/relay\/edge-pc$/);
});

test("没有 role 的旧行仍按 instanceId 合并", () => {
  const nodes = normalizeAndDedup([
    { id: "direct", name: "pc", url: "https://pc.example/mindfs", instanceId: "pc" },
    { id: "relay", name: "pc", relayUrl: "https://home.example/mindfs/relay/pc", instanceId: "pc" },
  ]).filter((n) => !n._syntheticSelf);

  assert.equal(nodes.length, 1);
  assert.equal(nodes[0].url, "https://pc.example/mindfs");
  assert.equal(nodes[0].relayUrl, "https://home.example/mindfs/relay/pc");
});