import { useSyncExternalStore } from "react";
import type { KanbanTask } from "../../shared/taskTypes";
import { taskTodoEntries, type TaskTodoEntry } from "./taskTodoModel";

/**
 * 任务卡「打开即已读」账本（G-YW）。
 *
 * 点开任务卡（看板卡或工作台卡）后，卡面上的各类提示（待办/提醒徽标、attention、
 * 结果摘要、正文预览）不再重复显示；服务端数据不动，纯前端呈现层。语义按稳定
 * 身份记账：待办徽标记稳定 todo id、结果记当时文本、正文记一次布尔。任务出现
 * 新的提问/审批/attention 会被赋予新的 id，于是重新亮起，直到再次打开。
 *
 * 例外（用户裁决）：问号类提问（worker_ask / router_question）不因「打开过卡片」
 * 退场——打开不等于回复。它们只随服务端派生状态消失（aux ask 解除 / question 置
 * answered / 换新 id），见 filterUnseenTodoEntries。
 *
 * 与 #196（fa49d04f，会话列表完成提示跨设备已读）不同：这本账只在当前浏览器
 * 生效，不落服务端，也不跨设备同步。任务卡提示是「看过卡面就不再挡视线」的
 * 呈现偏好，不是需要跨端一致的完成回执。
 */
export interface TaskCardAck {
  /** 已被看过的稳定 todo 入口 id（worker_ask / gate / router_question / router_alert / attention）。 */
  seenTodoIds: string[];
  /** 打开时结果摘要的原始文本；与当前一致才隐藏，结果更新后重新显示。 */
  result?: string;
  /** 正文预览是否已看过。 */
  body: boolean;
  updatedAt: number;
}

type AckMap = Record<string, TaskCardAck>;

const STORAGE_KEY = "mindfs.taskCardAck.v1";
const ACK_TTL_MS = 30 * 24 * 60 * 60 * 1000;

let cache: AckMap | null = null;
const listeners = new Set<() => void>();

function safeStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function normalizeAck(value: unknown): TaskCardAck | null {
  if (!value || typeof value !== "object") return null;
  const v = value as Record<string, unknown>;
  const seenTodoIds = Array.isArray(v.seenTodoIds)
    ? v.seenTodoIds.filter((id): id is string => typeof id === "string")
    : [];
  const result = typeof v.result === "string" ? v.result : undefined;
  const body = v.body === true;
  const updatedAt = typeof v.updatedAt === "number" && Number.isFinite(v.updatedAt) ? v.updatedAt : 0;
  return { seenTodoIds, result, body, updatedAt };
}

function load(): AckMap {
  if (cache) return cache;
  const next: AckMap = {};
  cache = next;
  const store = safeStorage();
  if (!store) return next;
  try {
    const raw = store.getItem(STORAGE_KEY);
    if (!raw) return next;
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object") return next;
    const now = Date.now();
    for (const [taskId, value] of Object.entries(parsed as Record<string, unknown>)) {
      const ack = normalizeAck(value);
      if (!ack) continue;
      if (now - ack.updatedAt > ACK_TTL_MS) continue;
      next[taskId] = ack;
    }
  } catch {
    // 存储损坏或读取被拒：当作空账，不影响卡片渲染。
  }
  return next;
}

function persist(): void {
  const store = safeStorage();
  if (!store || !cache) return;
  try {
    store.setItem(STORAGE_KEY, JSON.stringify(cache));
  } catch {
    // 配额或隐私模式写入失败：保留内存态，当次会话仍生效。
  }
}

function notify(): void {
  for (const cb of listeners) cb();
}

export function getTaskCardAck(taskId: string): TaskCardAck | undefined {
  if (!taskId) return undefined;
  return load()[taskId];
}

/**
 * 记录「已打开这张卡」：把当前仍在的提示身份并入已读集合。
 *
 * 并集而非覆盖：同一任务的多条提示可能在不同时间被打开过；只覆盖会把此前已读、
 * 这次仍存在的提示重新点亮。结果与正文各自独立记账。
 */
export function ackTaskCard(task: KanbanTask | null | undefined): void {
  const taskId = String(task?.id || "");
  if (!taskId) return;
  const map = load();
  const prev = map[taskId];
  const seen = new Set(prev?.seenTodoIds || []);
  for (const entry of taskTodoEntries(task)) seen.add(entry.id);
  const next: TaskCardAck = {
    seenTodoIds: Array.from(seen),
    result: task?.result_summary || "",
    body: true,
    updatedAt: Date.now(),
  };
  map[taskId] = next;
  persist();
  notify();
}

export function subscribeTaskCardAck(cb: () => void): () => void {
  listeners.add(cb);
  return () => {
    listeners.delete(cb);
  };
}

export function useTaskCardAck(taskId: string): TaskCardAck | undefined {
  return useSyncExternalStore(
    subscribeTaskCardAck,
    () => getTaskCardAck(taskId),
    () => getTaskCardAck(taskId),
  );
}

/**
 * 问号类提问：只随服务端状态退场，不因开卡已读隐藏。
 *
 * 用户裁决（task-197 语义调整）：打开任务卡不等于回复了提问，问号必须一直亮着，
 * 直到服务端不再派生出这条入口（ask_user_waiting 解除 / question 置 answered /
 * 换新 id）。其余提示类型仍按「开卡即已读」隐藏。
 */
const ALWAYS_VISIBLE_TODO_KINDS = new Set<string>(["worker_ask", "router_question"]);

/** 过滤掉已读过的稳定 todo 入口，只留下首次出现（或换新 id）的提示；问号类提问恒保留。 */
export function filterUnseenTodoEntries(
  entries: TaskTodoEntry[],
  ack: TaskCardAck | undefined,
): TaskTodoEntry[] {
  const seen = ack?.seenTodoIds;
  if (!seen || seen.length === 0) return entries;
  const seenSet = new Set(seen);
  return entries.filter(
    (entry) => ALWAYS_VISIBLE_TODO_KINDS.has(entry.kind) || !seenSet.has(entry.id),
  );
}

/** 结果摘要是否已被看过且文本未变；变了（新一轮结果）就重新显示。 */
export function isResultAcked(ack: TaskCardAck | undefined, rawResult: string | undefined): boolean {
  if (!ack) return false;
  return ack.result === (rawResult || "");
}