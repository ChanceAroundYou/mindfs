import { projectAccentStyle } from "../../shared/styles";
import { useProjectAccent } from "../../layout/ProjectNavigation";
import { useEffect, useState } from "react";
import { MainViewSwitcher } from "./MainViewSwitcher";
import type { MainViewMode } from "../../shared/navigationURL";

export function MobileNavigation({ root, ...props }: { root?: string | null; value: MainViewMode; onChange: (mode: MainViewMode) => void }) {
  const accentColor = useProjectAccent(root);
  const [typing, setTyping] = useState(false);
  useEffect(() => {
    const viewport = window.visualViewport;
    let baseline = window.innerHeight;
    function update() {
      const focused = document.activeElement?.matches('input, textarea, [contenteditable="true"]');
      if (!focused) baseline = window.innerHeight;
      const ime = parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--mindfs-ime-bottom"));
      setTyping(!!focused && (ime > 0 || baseline - (viewport?.height || window.innerHeight) > 100));
    }
    update();
    viewport?.addEventListener("resize", update);
    window.addEventListener("resize", update);
    document.addEventListener("focusin", update);
    document.addEventListener("focusout", update);
    const observer = new MutationObserver(update);
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["style"] });
    return () => {
      observer.disconnect();
      viewport?.removeEventListener("resize", update);
      window.removeEventListener("resize", update);
      document.removeEventListener("focusin", update);
      document.removeEventListener("focusout", update);
    };
  }, []);
  return typing ? null : <nav style={{ ...projectAccentStyle(accentColor), width: "100%", paddingBottom: "var(--mindfs-safe-area-bottom, env(safe-area-inset-bottom, 0px))" }}>
    <MainViewSwitcher {...props} accentColor={accentColor} compact />
  </nav>;
}
