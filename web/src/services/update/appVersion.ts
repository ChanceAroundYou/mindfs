// 版本身份在本项目里只有一种语义：semver 核心 + 构建号（发布 tag 形如 v0.5.5-1115）。
//
// 三处必须同一条公式，改一边就得改另一边：
//   · web/android/app/build.gradle 的 mindfsVersionCodeFromName → APK 的 android:versionCode
//   · server/internal/update/version.go 的 parseVersionParts    → 后端更新检查
//   · 本文件                                                     → 原生壳的更新提示
//
// 曾经的坏法是把版本截断到第一个非数字/点，于是 v0.5.5-1115 与 v0.5.5-1116 都变成
// [0,5,5]：装着 1115 的节点和手机永远显示「已是最新」，更新按钮点了也不动。
// git describe 的装饰（-<commits>-g<sha>[-dirty]）必须先整块剥掉，否则提交数会被读成版本段。

const describeDecoration = /-(\d+)-g([0-9a-fA-F]+)$/;

export function normalizeVersionLabel(value: string): string {
  return String(value || "").trim().replace(/^v/i, "");
}

export function versionParts(value: string): number[] | null {
  const text = normalizeVersionLabel(value).replace(/-dirty$/, "").replace(describeDecoration, "");
  if (!text) {
    return null;
  }
  const parts: number[] = [];
  for (const segment of text.split(/[.-]/)) {
    if (!segment) {
      continue;
    }
    // 非数字段（rc1、裸哈希、dev）不是可比较的版本段：停在这里，
    // 但已经解析出来的前导段仍然有效 —— 不把整个版本判为无效。
    if (!/^\d+$/.test(segment)) {
      break;
    }
    parts.push(Number.parseInt(segment, 10));
  }
  return parts.length ? parts : null;
}

export function isNewerVersion(latest: string, current: string): boolean {
  const latestParts = versionParts(latest);
  const currentParts = versionParts(current);
  if (!latestParts || !currentParts) {
    return normalizeVersionLabel(latest) !== normalizeVersionLabel(current);
  }
  const length = Math.max(latestParts.length, currentParts.length);
  for (let i = 0; i < length; i += 1) {
    const left = latestParts[i] || 0;
    const right = currentParts[i] || 0;
    if (left > right) return true;
    if (left < right) return false;
  }
  return false;
}

// 构建身份是 /health 报出来的完整 git describe（v0.5.7-4000-314-gcff8486f），
// 与发布身份（versionParts，剥掉提交数）不是同一件事：同 tag 的两个本机构建
// 发布身份相同，但内容不同。节点间判断「谁是最新」必须按完整构建比较。
type BuildIdentity = {
  label: string;
  /** semver 核心 + 构建号 + 提交数；哈希与 dirty 单独记。 */
  parts: number[];
  hash: string;
  dirty: boolean;
};

function parseBuildIdentity(value: string): BuildIdentity | null {
  const label = normalizeVersionLabel(value);
  if (!label) {
    return null;
  }
  const dirty = /-dirty$/i.test(label);
  const text = label.replace(/-dirty$/i, "");
  const decoration = text.match(describeDecoration);
  const core = decoration ? text.slice(0, decoration.index) : text;
  const coreParts = numericParts(core);
  if (!coreParts) {
    return null;
  }
  const commits = decoration ? Number.parseInt(decoration[1], 10) : null;
  return {
    label,
    parts: commits === null ? coreParts : [...coreParts, commits],
    hash: decoration ? decoration[2].toLowerCase() : "",
    dirty,
  };
}

function numericParts(text: string): number[] | null {
  if (!text) {
    return null;
  }
  const parts: number[] = [];
  for (const segment of text.split(/[.-]/)) {
    if (!segment) {
      continue;
    }
    if (!/^\d+$/.test(segment)) {
      break;
    }
    parts.push(Number.parseInt(segment, 10));
  }
  return parts.length ? parts : null;
}

function parsePartsCompare(left: number[], right: number[]): number {
  const length = Math.max(left.length, right.length);
  for (let i = 0; i < length; i += 1) {
    const a = left[i] || 0;
    const b = right[i] || 0;
    if (a > b) return 1;
    if (a < b) return -1;
  }
  return 0;
}

// 返回 1/0/-1；null 表示无法排序（同提交数的不同哈希、含未提交修改、无法解析）。
export function compareBuildVersions(left: string, right: string): number | null {
  const a = parseBuildIdentity(left);
  const b = parseBuildIdentity(right);
  if (!a || !b) {
    return null;
  }
  const order = parsePartsCompare(a.parts, b.parts);
  if (order !== 0) {
    return order;
  }
  if (a.label === b.label) {
    return 0;
  }
  if (a.dirty || b.dirty || a.hash !== b.hash) {
    return null;
  }
  return 0;
}

export type BuildDrift = "current" | "behind" | "diverged" | "unknown";

export type BuildDriftResult = {
  drift: BuildDrift;
  /** 参与比较的可达构建里最新的一个（drift=behind 时展示）。 */
  newest: string;
};

// 判断某个节点的构建在「可达节点」里是否最新。
//   current   与最新构建一致；
//   behind    落后于最新构建；
//   diverged  同一组版本号但内容不同（不同哈希/未提交修改），无法判断谁新；
//   unknown   版本无法解析，或没有可比较的参照。
export function resolveBuildDrift(version: string, fleet: string[]): BuildDriftResult {
  const self = parseBuildIdentity(version);
  if (!self) {
    return { drift: "unknown", newest: "" };
  }
  let top: BuildIdentity | null = null;
  const topLabels: string[] = [];
  for (const raw of fleet) {
    const candidate = parseBuildIdentity(raw);
    if (!candidate) {
      continue;
    }
    if (!top) {
      top = candidate;
      topLabels.push(candidate.label);
      continue;
    }
    const order = parsePartsCompare(candidate.parts, top.parts);
    if (order > 0) {
      top = candidate;
      topLabels.length = 0;
      topLabels.push(candidate.label);
    } else if (order === 0 && !topLabels.includes(candidate.label)) {
      topLabels.push(candidate.label);
    }
  }
  if (!top) {
    return { drift: "unknown", newest: "" };
  }
  const newest = topLabels[0] || top.label;
  const order = parsePartsCompare(self.parts, top.parts);
  if (order < 0) {
    return { drift: "behind", newest };
  }
  if (order > 0) {
    return { drift: "current", newest: self.label };
  }
  const others = topLabels.filter((label) => label !== self.label);
  if (others.length) {
    return { drift: "diverged", newest };
  }
  if (self.dirty) {
    return { drift: "unknown", newest: self.label };
  }
  return { drift: "current", newest: self.label };
}

// 与 gradle 同一条公式（android:versionCode 就是它算出来的）：Android 的安装器只认这个整数，
// 「同 semver 但构建号更大」必须由它区分。iOS 侧 CFBundleVersion 也按同一个数写。
//
// 分段宽度：build 占 10^4、patch 占 10^6、minor 占 10^8 ⇒ 可表示范围 major<21、minor<100、
// patch<100、build<10000，最大约 2.1e9，正好落在 Android versionCode 的 Int32 里。
// 旧公式是 `major*1e7 + minor*1e5 + patch*1e3 + build`，而我们的构建号已经四位（v0.5.5-1115）——
// build 溢出进 patch 的槽位：0.5.5-1115 算出 506116，0.5.6 只有 506001，
// 于是 Android 认为 0.5.6【更旧】、拒绝安装。改成分段宽度后 0.5.5-1115 = 5051116、
// 0.5.6 = 5060001，序关系恢复。新号码也比旧号码整体更大，装着旧公式包的机器能直接升上来。
export function nativeBuildCodeFromTag(tag: string): number {
  const parts = versionParts(tag);
  if (!parts || parts.length < 3) {
    return 0;
  }
  const [major, minor, patch, build = 0] = parts;
  // 越界不算数：算出来的序关系是错的，比「没有版本身份」更坏。
  // gradle 侧同样越界直接 fail，发布构建不会带着错号出厂。
  if (major >= 21 || minor >= 100 || patch >= 100 || build >= 10000) {
    return 0;
  }
  return Math.max(1, major * 100000000 + minor * 1000000 + patch * 10000 + build + 1);
}
