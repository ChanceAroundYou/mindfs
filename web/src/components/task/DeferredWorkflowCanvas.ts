import { deferredView } from "../common/deferredView";

export const WorkflowCanvas = deferredView("WorkflowCanvas", () => import("./WorkflowCanvas").then(m => m.WorkflowCanvas));
