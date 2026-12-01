import { test } from "vitest";
import assert from "node:assert/strict";
import { rawReadFileSync } from "./source-map.mjs";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");

test("session maintenance declares its own long deadline instead of the node liveness one", () => {
  const api = read("../src/services/session/sessionMaintenanceApi.ts");

  assert.match(api, /const MAINTENANCE_REQUEST_TIMEOUT_MS = 60_000;/, "diagnose/clean need a deadline sized for whole-transcript scans");
  assert.equal(
    (api.match(/AbortSignal\.timeout\(MAINTENANCE_REQUEST_TIMEOUT_MS\)/g) ?? []).length,
    3,
    "GET diagnose, GET runtime issues, and every POST share the same explicit deadline",
  );
});

test("transcript diagnosis compares bytes instead of allocating a string per line", () => {
  const diagnose = read("../../server/internal/sessionmaintenance/diagnose.go");

  assert.match(diagnose, /bytes\.Contains\(line, imageMarkerHint\)/, "a cheap prefilter keeps large transcripts fast");
  assert.doesNotMatch(diagnose, /strings\.Contains\(string\(line\)/, "per-line string conversion was the slow path behind the 10s timeout");
});