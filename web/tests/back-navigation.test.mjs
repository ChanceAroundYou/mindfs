import { afterEach, expect, test, vi } from "vitest";
import { initializeNavigation, navigateURLState, updateNavigationIndex, hasViewHistoryEntry, registerBackLayer, navigateBack, beginNavigationRestore, endNavigationRestore, replaceNavigationTarget } from "../src/services/platform/backNavigation.ts";
import { readURLState } from "../src/shared/navigationURL.ts";

afterEach(() => vi.unstubAllGlobals());

test("history restores destinations across back, forward, overlays and nodes", () => {
  const entries = [{ url: new URL("https://example.test/?root=p&node=a&view=workspace&vp_q=x"), state: null }];
  let index = 0;
  const history = {
    get state() { return entries[index].state; },
    replaceState(state, _, url) { entries[index] = { state, url: new URL(url, entries[index].url) }; },
    pushState(state, _, url) { entries.splice(++index, Infinity, { state, url: new URL(url, entries[index - 1].url) }); },
    back() { index--; }, forward() { index++; },
  };
  const window = { history, get location() { return entries[index].url; }, dispatchEvent: vi.fn() };
  vi.stubGlobal("window", window);
  initializeNavigation();
  const a = readURLState();
  navigateURLState({ ...a, view: "board" });
  const b = { ...readURLState(), node: "b", task: "t", taskRoot: "p", taskNode: "b" };
  navigateURLState(b);
  navigateURLState(b);
  beginNavigationRestore();
  navigateURLState({ ...b, session: "replay" });
  endNavigationRestore();
  expect(readURLState()).toEqual(b);
  replaceNavigationTarget(b);
  expect(entries).toHaveLength(3);
  const close = vi.fn();
  registerBackLayer({ close });
  history.back();
  expect(updateNavigationIndex({ state: history.state })).toBe(false);
  expect(close).toHaveBeenCalledOnce();
  expect(readURLState()).toEqual(b);
  expect(updateNavigationIndex({ state: history.state })).toBe(false);
  history.back();
  updateNavigationIndex({ state: history.state });
  expect(readURLState().view).toBe("board");
  history.back();
  updateNavigationIndex({ state: history.state });
  expect(readURLState()).toEqual(a);
  expect(hasViewHistoryEntry()).toBe(false);
  expect(navigateBack()).toBe(false);
  history.forward(); updateNavigationIndex({ state: history.state });
  history.forward(); updateNavigationIndex({ state: history.state });
  expect(readURLState()).toEqual(b);
});
