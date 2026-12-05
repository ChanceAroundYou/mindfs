import { test } from "vitest";
import assert from "node:assert/strict";
import { rawReadFileSync } from "./source-map.mjs";
import { pickTightestQuota } from "../src/components/agent/useAntigravityQuota.ts";
import { formatRemainingDetailed, remainingPercent } from "../src/components/agent/quotaFormat.ts";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");

const backend = read("../../server/internal/agent/antigravity/quota.go");
const pool = read("../../server/internal/agent/pool_config.go");
const service = read("../src/services/agent/antigravityQuota.ts");
const indicator = read("../src/components/agent/AntigravityQuotaIndicator.tsx");
const chips = read("../src/components/action/ComposerTopChips.tsx");
const zh = read("../src/i18n/locales/zh-CN-agents.ts");
const en = read("../src/i18n/locales/en-US-agents.ts");

function row(overrides) {
  return {
    key: "k",
    bucket: "Gemini Models",
    windowId: "weekly",
    label: "周",
    remaining: 50,
    resetText: "",
    resetAtText: "",
    resetInText: "",
    ...overrides,
  };
}

test("Antigravity 余额走官方 `agy -p /quota`，不猜 ACP 字段", () => {
  assert.match(backend, /exec\.CommandContext\(runCtx, command, "-p", "\/quota"\)/);
  assert.match(backend, /time\.RFC3339/);
  assert.match(backend, /parsed\.Year\(\) <= 1970/);
  assert.match(backend, /"weekly"/);
  assert.match(backend, /"five_hour"/);
  assert.match(pool, /AntigravityQuota\(ctx context\.Context/);
  assert.match(pool, /antigravity\.FetchQuota/);
  assert.match(service, /\/api\/agents\/antigravity\/quota/);
  assert.match(service, /new URLSearchParams\(\{ agent \}\)/);
});

test("胶囊取剩余最少的一条；并列时保留上游顺序", () => {
  const fiveHour = row({ key: "g/5h", windowId: "five_hour", label: "5h", remaining: 32 });
  const weekly = row({ key: "g/w", remaining: 24 });
  assert.equal(pickTightestQuota([fiveHour, weekly])?.key, "g/w");
  assert.equal(pickTightestQuota([fiveHour, row({ key: "g/w2", remaining: 32 })])?.key, "g/5h");
  assert.equal(pickTightestQuota([]), null);
  assert.equal(pickTightestQuota([row({ key: "x", remaining: null })])?.key, "x");
});

test("剩余百分比与 Codex 同口径，详情倒计时精确到分钟", () => {
  assert.equal(remainingPercent({ used_percent: 24 }), 76);
  assert.equal(remainingPercent({ used_percent: 120 }), 0);
  assert.equal(remainingPercent({ used_percent: -5 }), 100);
  assert.equal(remainingPercent(undefined), null);
  assert.deepEqual(formatRemainingDetailed(1_800, 0), { days: 0, hours: 0, minutes: 30 });
});

test("只对 antigravity 渲染，并接入输入区徽标带", () => {
  assert.match(indicator, /if \(agent !== "antigravity"\) return null/);
  assert.match(indicator, /if \(!status\?\.available \|\| rows\.length === 0\) return null/);
  assert.match(chips, /<AntigravityQuotaIndicator agent=\{agent\} refreshToken=\{codexRateLimitsRefreshToken\} nodeId=\{rootNodeId\} \/>/);
  assert.doesNotMatch(indicator, /Limit Reset/);
  assert.doesNotMatch(indicator, /resetCredits/);
});

test("新增文案中英成对", () => {
  for (const key of [
    "antigravityQuota.detailsTitle",
    "antigravityQuota.loadFailed",
    "antigravityQuota.detailsEmpty",
  ]) {
    assert.ok(zh.includes(`"${key}":`), `zh-CN missing ${key}`);
    assert.ok(en.includes(`"${key}":`), `en-US missing ${key}`);
  }
});