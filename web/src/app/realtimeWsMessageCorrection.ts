import { isTransientExchange } from "../services/session/sessionExchangeMerge";
import type { Session } from "../services/session";

type Exchange = NonNullable<Session["exchanges"]>[number] & { mindfs_id?: string };

/** 用权威正文替换同一回合的瞬时 agent 行，并按共同前后缀保留中间行的位置。 */
export function correctTransientAgentText(rows: Exchange[], mindfsID: string | undefined, content: string): Exchange[] {
  const id = String(mindfsID || "").trim();
  const matches = (row: Exchange) => (row.role === "agent" || row.role === "assistant") && String(row.mindfs_id || "").trim() === id;
  const indexes = rows.flatMap((row, index) => matches(row) && isTransientExchange(row) ? [index] : []);
  if (!indexes.length) {
    if (!content || rows.some((row) => matches(row) && !isTransientExchange(row))) return rows;
    return [...rows, { role: "agent", ...(id ? { mindfs_id: id } : {}), content, timestamp: new Date().toISOString() }];
  }
  const oldText = indexes.map((index) => String(rows[index].content || "")).join("");
  if (oldText === content) return rows;
  let prefix = 0;
  while (prefix < oldText.length && prefix < content.length && oldText[prefix] === content[prefix]) prefix++;
  // 不在 UTF-16 代理对中间切分：不同 emoji 可以共享高代理字符。
  if (prefix > 0 && prefix < oldText.length && /[\uD800-\uDBFF]/.test(oldText[prefix - 1]) && /[\uDC00-\uDFFF]/.test(oldText[prefix])) prefix--;
  let suffix = 0;
  while (suffix < oldText.length - prefix && suffix < content.length - prefix && oldText[oldText.length - 1 - suffix] === content[content.length - 1 - suffix]) suffix++;
  if (suffix > 0 && suffix < oldText.length && /[\uDC00-\uDFFF]/.test(oldText[oldText.length - suffix]) && /[\uD800-\uDBFF]/.test(oldText[oldText.length - suffix - 1])) suffix--;
  const oldEnd = oldText.length - suffix;
  const newEnd = content.length - suffix;
  const mapped = (offset: number) => {
    if (offset === oldText.length) return content.length;
    if (offset <= prefix) return offset;
    if (offset >= oldEnd) return newEnd + offset - oldEnd;
    return newEnd;
  };
  const result = [...rows];
  let oldOffset = 0;
  let newOffset = 0;
  for (const index of indexes) {
    oldOffset += String(rows[index].content || "").length;
    const nextOffset = mapped(oldOffset);
    result[index] = { ...rows[index], content: content.slice(newOffset, nextOffset) };
    newOffset = nextOffset;
  }
  return result;
}
