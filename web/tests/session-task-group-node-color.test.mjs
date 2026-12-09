import assert from "node:assert/strict";
import { test } from "vitest";

// 用户 2026-12-09：任务组图标和运行指示灯必须跟随节点色，和同节点下的会话行一致。
// 从 session-task-group.test.mjs 拆出：那个文件已到前端 500 行硬线。
test("任务组图标与指示灯跟随节点色，无节点色回退主题色", async () => {
  const React = (await import("react")).default;
  const { renderToString } = await import("react-dom/server");
  const { I18nProvider } = await import("../src/i18n/index.tsx");
  const { TaskSessionGroupHeader } = await import(
    "../src/components/session/TaskSessionGroupHeader.tsx"
  );
  const member = {
    key: "s1",
    name: "任务 A · run",
    presence: "running",
    updated_at: "2026-12-09T00:00:00Z",
  };
  const render = (props) =>
    renderToString(
      React.createElement(
        I18nProvider,
        null,
        React.createElement(TaskSessionGroupHeader, {
          taskId: "t1",
          label: "任务 A",
          number: "",
          expanded: true,
          onToggle() {},
          ...props,
        }),
      ),
    );

  const fromMember = render({ members: [{ ...member, _nodeColor: "#ff8c00" }] });
  assert.match(fromMember, /color:\s*#ff8c00/i, "成员节点色透传到图标");
  assert.match(fromMember, /1\.5px solid #ff8c00/i, "运行指示灯同用节点色");

  const fromProp = render({ members: [member], nodeColor: "#00aa88" });
  assert.match(fromProp, /#00aa88/i, "显式 nodeColor 优先");

  const fallback = render({ members: [member] });
  assert.match(fallback, /var\(--accent-color\)/, "无节点色时回退主题色");
});
