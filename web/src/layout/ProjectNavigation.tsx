import { createContext, useContext, useMemo, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useBackLayer } from "../hooks/useBackLayer";
import { useI18n } from "../i18n";
import { projectNameStyle, rootBadgeButtonStyle } from "../shared/rootBadgeStyle";

export type ProjectOption = { root: string; node: string; name: string; nodeName: string; color?: string };
export const ProjectNavigation = createContext<{
  projects: ProjectOption[];
  node: string;
  choose: (project: ProjectOption) => void;
  chat: (root: string, node: string) => void;
} | null>(null);

// Match both parts of the project identity. The same root may exist on multiple nodes.
export function useProjectAccent(root?: string | null, node?: string | null, fallback?: string | null) {
  const navigation = useContext(ProjectNavigation);
  const id = node || navigation?.node;
  const project = root && id ? navigation?.projects.find(p => p.node === id && p.root === root) : undefined;
  return project?.color?.trim() || fallback?.trim() || undefined;
}

export function ProjectPicker({ root, children }: { root: string; children: ReactNode }) {
  const context = useContext(ProjectNavigation);
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [anchor, setAnchor] = useState({ left: 0, top: 0, width: 0 });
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
    <button type="button" className="project-header-action" aria-expanded={open} aria-haspopup="dialog" title={t("nav.chooseProject")}
      style={{ ...rootBadgeButtonStyle, ...projectNameStyle, cursor: "pointer",
        display: "inline-flex", alignItems: "center", gap: 4, color: selected?.color || "var(--text-color)" }}
      onClick={event => {
        const rect = event.currentTarget.getBoundingClientRect();
        const width = Math.min(window.innerWidth - 16, window.innerWidth < 480 ? window.innerWidth - 16 : 320);
        const left = window.innerWidth < 480 ? 8 : Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
        setAnchor({ left, top: rect.bottom + 6, width });
        setOpen(true);
      }}>
      <span style={{ minWidth: 0 }}>{selected?.name || root}</span>
      <svg aria-hidden="true" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5"
        strokeLinecap="round" strokeLinejoin="round" style={{ flexShrink: 0, transform: open ? "rotate(180deg)" : undefined }}>
        <path d="m6 9 6 6 6-6" />
      </svg>
    </button>
    {open && createPortal(<div style={{ position: "fixed", inset: 0, zIndex: 4100 }} onClick={close}
      onKeyDown={e => { if (e.key === "Escape") close(); }}>
      <div role="dialog" aria-label={t("nav.chooseProject")} onClick={e => e.stopPropagation()}
        style={{ position: "absolute", ...anchor, background: "var(--menu-solid-bg, var(--menu-bg))", color: "var(--text-color)", padding: 8,
          boxSizing: "border-box", maxHeight: "65dvh", overflow: "auto", borderRadius: 12,
          border: "1px solid var(--border-color)", boxShadow: "0 8px 28px #0002" }}>
        <input type="search" aria-label={t("nav.searchProject")} placeholder={t("nav.searchProject")} value={query}
          onChange={e => setQuery(e.target.value)} style={{ boxSizing: "border-box", width: "100%", padding: 9, background: "transparent",
            color: "inherit", borderRadius: 7, border: "1px solid var(--border-color)" }} />
        {!groups.length && <p>{t("nav.noResults")}</p>}
        {groups.map(rows => <section key={rows[0].node}>
          <strong style={{ display: "block", fontSize: 12, padding: "10px 8px 4px", color: "var(--text-secondary)" }}>{rows[0].nodeName}</strong>
          {rows.map(item => <button key={item.root} type="button" aria-current={item === selected}
            onClick={() => { close(); context.choose(item); }}
            style={{ display: "flex", alignItems: "center", gap: 6, width: "100%", textAlign: "left", border: 0, borderRadius: 6, padding: "11px 8px", fontWeight: 600,
              cursor: "pointer", overflowWrap: "anywhere", background: item === selected ? "var(--node-row-selected-bg)" : "transparent",
              color: item.color || "inherit" }}><span style={{ minWidth: 0, flex: 1 }}>{item.name}</span>{item === selected && (
                <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" style={{ flexShrink: 0 }}>
                  <path d="m5 12 4 4L19 6" />
                </svg>
              )}</button>)}
        </section>)}
      </div>
    </div>, document.body)}
  </>;
}
