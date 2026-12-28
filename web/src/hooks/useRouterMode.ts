import { useEffect } from "react";
import { readURLState } from "../shared/navigationURL";
import { navigateURLState, NAVIGATION_CHANGE_EVENT } from "../services/platform/backNavigation";
import { useState } from "react";

export function useRouterMode(root: string, node: string) {
  const readMode = () => {
    const target = readURLState();
    return target.view === "board" && target.root === root && (!target.node || target.node === node) ? target.router : undefined;
  };
  const [selected, select] = useState(readMode);
  useEffect(() => {
    const restore = () => { if (readURLState().view === "board") select(readMode()); };
    window.addEventListener(NAVIGATION_CHANGE_EVENT, restore);
    return () => window.removeEventListener(NAVIGATION_CHANGE_EVENT, restore);
  }, [root, node]);
  const setSelected = (router: "board" | "split" | "chat") => {
    if (router === (selected ?? "board")) return;
    select(router);
    navigateURLState({ ...readURLState(), root, node, view: "board", router });
  };
  return { selected, setSelected };
}
