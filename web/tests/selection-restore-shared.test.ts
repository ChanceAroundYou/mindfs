import { expect, test } from "vitest";
import { mergeRestoredSelection } from "../src/app/mergeRestoredSelection";
import { toSessionItem } from "../src/app/appSession";
import { parseTaskSessionErrorMessage } from "../src/shared/sessionErrorMessage";
import type { Session } from "../src/services/session";

test("晚到的同名项目会话只能更新相同节点、项目和会话", () => {
  const current = toSessionItem("r", { key: "k", _nodeId: "pc" })!;
  const merge = (node: string, root = "r", key = "k") =>
    mergeRestoredSelection(current, "r", root, key, {} as Session, toSessionItem, node);
  expect(merge("hasee")).toBe(current);
  expect(merge("pc", "other")).toBe(current);
  expect(merge("pc", "r", "other")).toBe(current);
  expect(merge("pc")).not.toBe(current);
  expect(merge("pc")?._nodeId).toBe("pc");
});
test("任务与会话展示相同的消息，保留未知格式", () => {
  expect(parseTaskSessionErrorMessage('{"message":" test "}')).toBe("test");
  expect(parseTaskSessionErrorMessage(" plain ")).toBe("plain");
  expect(parseTaskSessionErrorMessage("{}")).toBe("{}");
});
