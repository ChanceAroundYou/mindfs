import { useCallback } from "react";

import { currentShellBundleName, forceRefreshShell } from "../services/platform/shellUpdate";

/** 「关于」页展示当前入口 bundle，并提供强制清壳重载。 */
export function useShellRefresh() {
  const refresh = useCallback(() => {
    void forceRefreshShell();
  }, []);
  return { bundle: currentShellBundleName(), refresh };
}