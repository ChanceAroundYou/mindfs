import { expect, it, vi } from "vitest";
vi.mock("react", () => ({ useCallback: (fn: unknown) => fn, useRef: (value: unknown) => ({ current: value }) }));
vi.mock("../src/services/net/api", () => ({ protectedAPIReady: () => true }));
vi.mock("../src/services/net/error", () => ({ reportError: vi.fn() }));
vi.mock("../src/services/tasks", () => ({ fetchTaskIndex: vi.fn() }));
import { fetchTaskIndex } from "../src/services/tasks";
import { useTaskBoardIndex } from "../src/app/useTaskBoardIndex";

it.each(["success", "failure"])('clears loading after index %s', async (outcome) => {
  const setLoading = vi.fn();
  const fetch = vi.mocked(fetchTaskIndex);
  if (outcome === "success") fetch.mockResolvedValueOnce({ tasks: [] });
  else fetch.mockRejectedValueOnce(new Error("offline"));
  const load = useTaskBoardIndex({
    mainView: "chat", currentRootIdRef: { current: "r" }, currentRootNodeIdRef: { current: "new-node" },
    managedRootByIdRef: { current: {} }, taskDetailsByIdRef: { current: {} }, kanbanLoadSeqRef: { current: 0 }, kanbanAbortRef: { current: null },
    setKanbanTasksLoading: setLoading, t: (s: string) => s, loadKanbanTasks: vi.fn(), applyTaskDetails: vi.fn(), pruneTaskDetails: vi.fn(),
  } as never);
  await load("r");
  expect(setLoading).toHaveBeenLastCalledWith(false);
});
