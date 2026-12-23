import { test } from "vitest";
import assert from "node:assert/strict";
import { rawReadFileSync } from "./source-map.mjs";

const read = (path) => rawReadFileSync(new URL(path, import.meta.url), "utf8");

test("session maintenance does not impose a client-side request deadline", () => {
  const api = read("../src/services/session/sessionMaintenanceApi.ts");

  assert.doesNotMatch(
    api,
    /MAINTENANCE_REQUEST_TIMEOUT_MS|AbortSignal\.timeout|signal:/,
    "diagnose/clean are user-triggered long operations and must stay unlimited on the client",
  );
});

test("transcript diagnosis compares bytes instead of allocating a string per line", () => {
  const diagnose = read("../../server/internal/sessionmaintenance/diagnose.go");

  assert.match(diagnose, /bytes\.Contains\(line, imageMarkerHint\)/, "a cheap prefilter keeps large transcripts fast");
  assert.doesNotMatch(diagnose, /strings\.Contains\(string\(line\)/, "per-line string conversion was the slow path behind the 10s timeout");
});