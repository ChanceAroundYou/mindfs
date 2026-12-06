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

test("胶囊文本与 Codex 同构：只报窗口，模型族名留给详情分组", () => {
  // 上游桶名（"Gemini Models" / "Claude and GPT models"）是变长英文串，塞进胶囊
  // 会把两边撑得不一样宽；同一个窗口 id 在两个桶下各有一条，桶名只在详情里区分。
  assert.match(indicator, /const chipName = tightest \? tightest\.label : ""/);
  assert.doesNotMatch(indicator, /chipName = tightest \? `\$\{tightest\.bucket\}/);
  const chipStyle = (path) =>
    (read(path).match(/borderRadius: "999px".*/) || [""])[0];
  assert.equal(
    chipStyle("../src/components/agent/AntigravityQuotaIndicator.tsx"),
    chipStyle("../src/components/agent/CodexRateLimitIndicator.tsx"),
    "antigravity 胶囊样式必须与 Codex 一致",
  );
  // 桶名仍要出现在详情分组，否则两条同名窗口无法区分。
  assert.match(indicator, /\{row\.bucket\}/);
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