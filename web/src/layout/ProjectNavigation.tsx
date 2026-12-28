import { createContext, useContext, useMemo, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useBackLayer } from "../hooks/useBackLayer";
import { useI18n } from "../i18n";
import { rootBadgeButtonStyle } from "../shared/rootBadgeStyle";

export type ProjectOption = { root: string; node: string; name: string; nodeName: string; color?: string };
export const ProjectNavigation = createContext<{
  projects: ProjectOption[];
  node: string;
  choose: (project: ProjectOption) => void;
  chat: (root: string, node: string) => void;
} | null>(null);

export function ProjectPicker({ root, children }: { root: string; children: ReactNode }) {
  const context = useContext(ProjectNavigation);
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [anchor, setAnchor] = useState({ left: 0, top: 0 });
  const close = () => { setOpen(false); setQuery(""); };
  useBackLayer(open, close);
  const groups = useMemo(() => {
    const result = new Map<string, ProjectOption[]>();
    const text = query.trim().toLowerCase();
    if (open) for (const item of context?.projects || []) {
      if (![item.name, item.nodeName, item.root, item.node].join(" ").toLowerCase().includes(text)) continue;
      const rows = result.get(item.node) || [];
      rows.push(item);
      result.set(item.node, rows);
    }
    return [...result.values()];
  }, [context?.projects, query, open]);
  if (!context || !context.projects.length) return <>{children}</>;
  const selected = context.projects.find(p => p.node === context.node && p.root === root);
  return <>
    <button type="button" aria-expanded={open} aria-haspopup="dialog" title={t("nav.chooseProject")}
      style={{ ...rootBadgeButtonStyle, cursor: "pointer", maxWidth: "min(35vw, 260px)", minWidth: 0,
        display: "inline-flex", alignItems: "center", gap: 4, color: selected?.color || "var(--text-color)", background: "var(--node-badge-bg)" }}
      onClick={event => {
        const rect = event.currentTarget.getBoundingClientRect();
        setAnchor({ left: Math.max(8, Math.min(rect.left, window.innerWidth - 328)), top: rect.bottom + 6 });
        setOpen(true);
      }}>
      <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{selected?.name || root}</span> ▾
    </button>
    {open && createPortal(<div style={{ position: "fixed", inset: 0, zIndex: 4100 }} onClick={close}
      onKeyDown={e => { if (e.key === "Escape") close(); }}>
      <div role="dialog" aria-label={t("nav.chooseProject")} onClick={e => e.stopPropagation()}
        style={{ position: "absolute", ...anchor, background: "var(--menu-solid-bg, var(--menu-bg))", color: "var(--text-color)", padding: 8,
          width: "min(320px, calc(100vw - 16px))", maxHeight: "65dvh", overflow: "auto", borderRadius: 12,
          border: "1px solid var(--border-color)", boxShadow: "0 8px 28px #0002" }}>
        <input type="search" aria-label={t("nav.searchProject")} placeholder={t("nav.searchProject")} value={query}
          onChange={e => setQuery(e.target.value)} style={{ width: "100%", padding: 9, background: "transparent",
            color: "inherit", borderRadius: 7, border: "1px solid var(--border-color)" }} />
        {!groups.length && <p>{t("nav.noResults")}</p>}
        {groups.map(rows => <section key={rows[0].node}>
          <strong style={{ display: "block", fontSize: 12, padding: "10px 8px 4px", color: "var(--text-secondary)" }}>{rows[0].nodeName}</strong>
          {rows.map(item => <button key={item.root} type="button" aria-current={item === selected}
            onClick={() => { close(); context.choose(item); }}
            style={{ display: "block", width: "100%", textAlign: "left", border: 0, borderRadius: 6, padding: "11px 8px",
              cursor: "pointer", overflowWrap: "anywhere", background: item === selected ? "var(--node-row-selected-bg)" : "transparent",
              color: item.color || "inherit" }}>{item.name}{item === selected ? " ✓" : ""}</button>)}
        </section>)}
      </div>
    </div>, document.body)}
  </>;
}
