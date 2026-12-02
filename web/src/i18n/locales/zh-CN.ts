import { zhCNSessions } from "./zh-CN-sessions";
import { zhCNTasks } from "./zh-CN-tasks";
import { zhCNProjects } from "./zh-CN-projects";
import { zhCNAgents } from "./zh-CN-agents";
import { zhCNWorkspace } from "./zh-CN-workspace";
import { zhCNNodes } from "./zh-CN-nodes";
export const zhCN = {
  ...zhCNSessions,
  ...zhCNTasks,
  ...zhCNProjects,
  ...zhCNAgents,
  ...zhCNWorkspace,
  ...zhCNNodes,
} as const;
