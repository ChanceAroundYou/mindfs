// Claude 家族模型名的唯一归一处：短别名（of/op/os/ok）只作为输入兼容，
// 输出恒为全名 fable/opus/sonnet/haiku；[1m] 后缀原样保留。
// 放在 shared 下是因为 app 层不允许 import components/。

export function strip1MSuffix(model: string): string {
  const trimmed = String(model || "").trim();
  return trimmed.toLowerCase().endsWith("[1m]") ? trimmed.slice(0, -4).trim() : trimmed;
}

export function has1MSuffix(model: string): boolean {
  return String(model || "").trim().toLowerCase().endsWith("[1m]");
}

export function isClaudeAgentName(name?: string | null): boolean {
  return String(name || "").trim().toLowerCase() === "claude";
}

export function isClaudeAliasModelName(model: string): boolean {
  const base = strip1MSuffix(model).trim().toLowerCase();
  return (
    base === "fable" ||
    base === "opus" ||
    base === "sonnet" ||
    base === "haiku" ||
    base === "of" ||
    base === "op" ||
    base === "os" ||
    base === "ok" ||
    base === "default"
  );
}

export function resolveClaudeBaseAlias(base: string): string {
  const trimmed = String(base || "").trim();
  if (!trimmed) return "";
  const lower = trimmed.toLowerCase();
  if (lower === "fable" || lower === "of") return "fable";
  if (lower === "opus" || lower === "op") return "opus";
  if (lower === "sonnet" || lower === "os") return "sonnet";
  if (lower === "haiku" || lower === "ok") return "haiku";
  return trimmed;
}

export function claudeModelBase(model: string): string {
  if (!isClaudeAliasModelName(model)) return strip1MSuffix(model);
  return resolveClaudeBaseAlias(strip1MSuffix(model));
}

export function with1MSuffix(model: string, enabled: boolean): string {
  const base = strip1MSuffix(model);
  if (!base) return "";
  if (isClaudeAliasModelName(base)) {
    const alias = resolveClaudeBaseAlias(base);
    if (!alias) return "";
    return enabled ? `${alias}[1m]` : alias;
  }
  return enabled ? `${base}[1m]` : base;
}

export function modelBaseForAgent(agentName: string | undefined, model: string): string {
  const base = strip1MSuffix(model);
  if (!isClaudeAgentName(agentName) || !isClaudeAliasModelName(base)) return base;
  return resolveClaudeBaseAlias(base);
}

// 发往服务端的模型名归一：短别名换成全名，[1m] 后缀保留，其他模型原样。
export function canonicalClaudeModel(model: string): string {
  const trimmed = String(model || "").trim();
  if (!trimmed || trimmed.toLowerCase() === "default") return trimmed;
  if (!isClaudeAliasModelName(trimmed)) return trimmed;
  const alias = resolveClaudeBaseAlias(strip1MSuffix(trimmed));
  return has1MSuffix(trimmed) ? `${alias}[1m]` : alias;
}

export function canonicalModelForAgent(agentName: string | undefined, model: string): string {
  if (!isClaudeAgentName(agentName)) return String(model || "").trim();
  return canonicalClaudeModel(model);
}