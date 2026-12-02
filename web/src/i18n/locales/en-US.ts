import { enUSSessions } from "./en-US-sessions";
import { enUSTasks } from "./en-US-tasks";
import { enUSProjects } from "./en-US-projects";
import { enUSAgents } from "./en-US-agents";
import { enUSWorkspace } from "./en-US-workspace";
import { enUSNodes } from "./en-US-nodes";
export const enUS = {
  ...enUSSessions,
  ...enUSTasks,
  ...enUSProjects,
  ...enUSAgents,
  ...enUSWorkspace,
  ...enUSNodes,
} as const;
