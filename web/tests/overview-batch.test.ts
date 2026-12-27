import { expect, test, vi } from "vitest";
import { OverviewBatch } from "../src/app/overviewBatch";

test("discovery reuses nodes only within the same active overview refresh", async () => {
  const batch = new OverviewBatch<string>();
  const fetch = vi.fn(async () => "rows");
  const first = batch.begin("a:0")("home", fetch);
  const expanded = batch.begin("a:0");
  expect(expanded("home", fetch)).toBe(first);
  await expanded("remote", fetch);
  expect(fetch).toHaveBeenCalledTimes(2);
  await batch.begin("a:1")("home", fetch);
  await batch.begin("b:1")("home", fetch);
  batch.clear();
  await batch.begin("b:1")("home", fetch);
  expect(fetch).toHaveBeenCalledTimes(5);
});

test("a fast node finishing before the root index is reused only during discovery", async () => {
  const batch = new OverviewBatch<string>();
  const fetch = vi.fn(async () => "row");
  await batch.begin("initial")("home", fetch);
  batch.finish(true);
  const complete = batch.begin("initial");
  await Promise.all([complete("home", fetch), complete("remote", fetch)]);
  expect(fetch).toHaveBeenCalledTimes(2);
  batch.finish(false);
  await batch.begin("initial")("home", fetch);
  expect(fetch).toHaveBeenCalledTimes(3);
});
