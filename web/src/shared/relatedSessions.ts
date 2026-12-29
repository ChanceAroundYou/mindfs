export type RelatedSession = {
  source_session: string;
  session_name?: string;
  agent?: string;
  created_at?: string;
  updated_at?: string;
};

export function normalizeRelatedSessions(raw: unknown): RelatedSession[] {
  if (!raw) return [];
  const list = Array.isArray(raw) ? raw : [raw];
  const normalized = list.map((item) => {
    if (!item || typeof item !== "object") return null;
    const value = item as Record<string, unknown>;
    const source = (typeof value.source_session === "string" && value.source_session) || (typeof value.sourceSession === "string" && value.sourceSession) || (typeof value.session_key === "string" && value.session_key) || "";
    if (!source) return null;
    return {
      source_session: source,
      session_name: (typeof value.session_name === "string" && value.session_name) || undefined,
      agent: typeof value.agent === "string" ? value.agent : undefined,
      created_at: typeof value.created_at === "string" ? value.created_at : undefined,
      updated_at: typeof value.updated_at === "string" ? value.updated_at : undefined,
    };
  }).filter((v): v is NonNullable<typeof v> => v !== null) as RelatedSession[];
  const dedup = new Map<string, RelatedSession>();
  normalized.forEach((item) => {
    const existing = dedup.get(item.source_session);
    if (!existing) {
      dedup.set(item.source_session, item);
      return;
    }
    const existingTime = Date.parse(existing.updated_at || existing.created_at || "") || 0;
    const itemTime = Date.parse(item.updated_at || item.created_at || "") || 0;
    const [latest, prior] = itemTime >= existingTime ? [item, existing] : [existing, item];
    dedup.set(item.source_session, {
      ...latest,
      session_name: latest.session_name || prior.session_name,
      agent: latest.agent || prior.agent,
      created_at: latest.created_at || prior.created_at,
    });
  });
  return Array.from(dedup.values()).sort((left, right) => {
    const leftTime = Date.parse(left.updated_at || left.created_at || "") || 0;
    const rightTime = Date.parse(right.updated_at || right.created_at || "") || 0;
    return rightTime - leftTime;
  });
}
