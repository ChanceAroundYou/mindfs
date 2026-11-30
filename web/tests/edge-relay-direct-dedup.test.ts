import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "vitest";
import { scopeKey } from "../src/shared/scope.ts";
import { multiProjectGroupScope } from "../src/services/session/groupScope.ts";
import {
  NODE_IDENTITY_RETRY_MS,
  recordIdentityProbeAttempt,
  shouldProbeNodeIdentity,
} from "../src/app/nodeIdentitySync.ts";

const here = path.dirname(fileURLToPath(import.meta.url));
const webRoot = path.resolve(here, "..");

test("同一实例的 relay/direct 节点标识按物理 root_path 合并成一个项目组", () => {
  const roots = {
    [scopeKey("direct-edge", "projects")]: { root_path: "C:\\Users\\10178\\projects" },
    [scopeKey("relay-edge", "projects")]: { root_path: "C:/Users/10178/projects/" },
  };

  assert.equal(
    multiProjectGroupScope({ _nodeId: "direct-edge", rootId: "projects" }, roots),
    multiProjectGroupScope({ _nodeId: "relay-edge", rootId: "projects" }, roots),
    "同一 edge 的两条通道必须落到同一个物理项目",
  );
});

test("不同节点上的同名项目路径不同时仍然保留两份", () => {
  const roots = {
    [scopeKey("pc", "docs")]: { root_path: "C:\\Users\\10178\\projects\\docs" },
    [scopeKey("fn", "docs")]: { root_path: "/vol1/projects/docs" },
  };

  assert.notEqual(
    multiProjectGroupScope({ _nodeId: "pc", rootId: "docs" }, roots),
    multiProjectGroupScope({ _nodeId: "fn", rootId: "docs" }, roots),
    "跨节点同名项目不能被 rootId 合并",
  );
});

test("没有 root_path 时退回节点 id，不误合并", () => {
  const roots = {};
  assert.notEqual(
    multiProjectGroupScope({ _nodeId: "direct-edge", rootId: "projects" }, roots),
    multiProjectGroupScope({ _nodeId: "relay-edge", rootId: "projects" }, roots),
  );
});

test("路径只归一分隔符，不折大小写（Linux 上大小写不同是两个项目）", () => {
  const roots = {
    [scopeKey("pc", "docs")]: { root_path: "/srv/Docs" },
    [scopeKey("fn", "docs")]: { root_path: "/srv/docs" },
  };

  assert.notEqual(
    multiProjectGroupScope({ _nodeId: "pc", rootId: "docs" }, roots),
    multiProjectGroupScope({ _nodeId: "fn", rootId: "docs" }, roots),
  );
});

test("身份探测失败后冷却期外允许重试，成功后因已有 instanceId 停止", () => {
  const attempts = new Map<string, number>();
  const edge = { id: "edge-node" };

  assert.equal(shouldProbeNodeIdentity(edge, 1000, NODE_IDENTITY_RETRY_MS, attempts), true);
  recordIdentityProbeAttempt("edge-node", 1000, attempts);
  assert.equal(
    shouldProbeNodeIdentity(edge, 1000 + NODE_IDENTITY_RETRY_MS - 1, NODE_IDENTITY_RETRY_MS, attempts),
    false,
    "冷却期内不重复探测",
  );
  assert.equal(
    shouldProbeNodeIdentity(edge, 1000 + NODE_IDENTITY_RETRY_MS, NODE_IDENTITY_RETRY_MS, attempts),
    true,
    "节点表变化时失败节点可以再次学习身份",
  );
  assert.equal(
    shouldProbeNodeIdentity({ id: "edge-node", instanceId: "pc" }, 1000 + NODE_IDENTITY_RETRY_MS, NODE_IDENTITY_RETRY_MS, attempts),
    false,
    "学到 instanceId 后不再探测",
  );
});

test("nodes.changed 同步节点表后重新学习身份", () => {
  const source = fs.readFileSync(path.join(webRoot, "src/app/realtimeWsHandlers.ts"), "utf8");
  assert.match(
    source,
    /"nodes\.changed":[\s\S]{0,900}?applyNodesFromServer\(ns as any\);[\s\S]{0,300}?learnNodeIdentitiesOnce\(\);/,
    "relay 行晚到时必须重试身份学习，否则直连/relay 两行无法合并",
  );
});