import { deferredView } from "../common/deferredView";

export const SessionViewer = deferredView("SessionViewer", () =>
  import("./SessionViewer").then((module) => module.SessionViewer),
);
