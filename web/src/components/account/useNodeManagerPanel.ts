import React from "react";
import { useI18n } from "../../i18n/index";
import { appPath } from "../../services/net/base";
import { protectedJSON } from "../../services/net/api";
import { controlPath } from "../../services/net/controlPlane";
import { isWorkerNodeRole, normalizeNodeRole, type NormalizedNodeRole } from "../../shared/nodeRole";
import { useRefreshSpin } from "../../hooks/useRefreshSpin";
import { confirmDialog } from "../../services/dialog";
import {
  addNode,
  getNodes,
  isSelfNodeConnection,
  learnNodeInstanceId,
  learnNodeRole,
  moveNode,
  nodeBaseKey,
  nodeRouteBase,
  removeNode,
  updateNode,
  type NodeConnection,
} from "../../services/net/nodeRegistry";
import { markNodeReachable, markNodeUnreachable } from "../../services/net/nodeHealth";
import { fetchTakeoverEligibility, type NodeTakeoverEligibility } from "../../services/net/nodeEligibility";

type ProbeStatus = "checking" | "online" | "offline";

// 既存节点的探测：走 app 真实请求链路，用 appPath 按 nodeId 解析地址
// —— 这样原生壳下 local 的 url 为空时也能正确回落到当前连接的服务器。
// 刻意不套 withNodeRetry：探测要的是快速反馈，不是重试。
async function probeNode(nodeId: string, timeoutMs = 4000): Promise<ProbeStatus> {
  let timer = 0;
  try {
    await Promise.race([
      protectedJSON<unknown>(appPath("/api/agents", nodeId)),
      new Promise((_resolve, reject) => {
        timer = window.setTimeout(() => reject(new Error("node_probe_timeout")), timeoutMs);
      }),
    ]);
    // 探活本身也是一次真实请求，结果并进统一的节点健康表：
    // 面板的 probeStatus 保留（它有 checking 这一态），但「谁连不上」只在一个地方有答案。
    markNodeReachable(nodeId);
    return "online";
  } catch {
    markNodeUnreachable(nodeId, "probe");
    return "offline";
  } finally {
    if (timer) window.clearTimeout(timer);
  }
}

// 探角色走 /health 而不是 /api/node-info：后者自己在控制面前缀表里，
// worker 上必然 403，于是每个运行节点都会被误判成「离线」。
// /health 是公开端点且刻意不在控制面表内，worker 照常 200 并报出 role。
// instanceId 是边控端自报的控制面身份：主控据此把 relay 通道并回同一台机器的节点行。
type NodeRoleInfo = { ok?: boolean; role?: string; instanceId?: string };

async function fetchNodeRole(nodeId: string, timeoutMs = 4000): Promise<NodeRoleInfo | null> {
  let timer = 0;
  try {
    const payload = await Promise.race([
      protectedJSON<NodeRoleInfo>(appPath("/health", nodeId)),
      new Promise<NodeRoleInfo>((resolve) => {
        timer = window.setTimeout(() => resolve({}), timeoutMs);
      }),
    ]);
    return payload || null;
  } catch {
    return null;
  } finally {
    if (timer) window.clearTimeout(timer);
  }
}

// 待加入节点的地址校验+归一：候选地址还不是节点，appPath 解析不了，只能自己拼。
// 与 addNode 内部 normalizeExplicitNodeBase 的"去尾斜杠"保持一致。
function normalizeInputUrl(raw: string): string {
  const trimmed = String(raw || "").trim();
  const withScheme = /^[a-z]+:\/\//i.test(trimmed) ? trimmed : `https://${trimmed}`;
  const url = new URL(withScheme);
  url.hash = "";
  return url.toString().replace(/\/+$/, "");
}

type UseNodeManagerPanelOptions = {
  onClose: () => void;
  onRefreshAll?: () => Promise<void>;
  embedded?: boolean;
};

export function useNodeManagerPanel({ onClose, onRefreshAll, embedded = false }: UseNodeManagerPanelOptions) {
  const { t } = useI18n();
  const rootRef = React.useRef<HTMLDivElement | null>(null);
  // 不用 state 镜像节点列表（镜像会变陈旧：改完名面板不刷新，要重载才显示）。
  // 沿用被替换掉的三个 popover 的既有约定——渲染时直接读 getNodes()，
  // 节点变化只负责强制一次重渲染。
  const [, bumpNodesVersion] = React.useReducer((n: number) => n + 1, 0);
  const [probeStatus, setProbeStatus] = React.useState<Record<string, ProbeStatus>>({});
  // 角色探测结果：nodeId → 归一角色。worker 按配置不提供前端，前端入口据此隐藏；
  // controller / edge 照常显示。空表表示尚未探到，不做任何角色判断。
  const [nodeRoles, setNodeRoles] = React.useState<Record<string, NormalizedNodeRole>>({});
  const [takeoverEligibility, setTakeoverEligibility] = React.useState<Record<string, NodeTakeoverEligibility>>({});
  const [editingId, setEditingId] = React.useState<string | null>(null);
  const [draftName, setDraftName] = React.useState("");
  const [draftUrl, setDraftUrl] = React.useState("");
  const [draftColor, setDraftColor] = React.useState("");
  const [editBusy, setEditBusy] = React.useState(false);
  const [addOpen, setAddOpen] = React.useState(false);
  const [addName, setAddName] = React.useState("");
  const [addUrl, setAddUrl] = React.useState("");
  const [addBusy, setAddBusy] = React.useState(false);
  const [addError, setAddError] = React.useState("");
  const [promote, setPromote] = React.useState<{ id: string; state: string; nodeId: string } | null>(null);
  const [promoteBusy, setPromoteBusy] = React.useState(false);
  const [promoteError, setPromoteError] = React.useState("");
  const [promoteNotice, setPromoteNotice] = React.useState("");
  const [error, setError] = React.useState("");

  const runProbe = React.useCallback(async () => {
    const list = getNodes();
    setProbeStatus(Object.fromEntries(list.map((n) => [n.id, "checking" as ProbeStatus])));
    // 并发探测、逐个回填，不等全部完成
    await Promise.all(
      list.map(async (n) => {
        const [status, info] = await Promise.all([probeNode(n.id), fetchNodeRole(n.id)]);
        setProbeStatus((prev) => ({ ...prev, [n.id]: status }));
        // 探活顺带学到设备身份：主控用 relay 只知道 instance_id，节点行只有靠这条
        // 才能跟 relay 通道对上号。只在值变化时整表写回一次（每次探活都会走到这里）。
        const instanceId = String(info?.instanceId || "").trim();
        if (instanceId && !isSelfNodeConnection(n)) learnNodeInstanceId(n.id, instanceId);
        // 只有真的拿到 role 才下判断。原来探不到也会走 else 分支把标记抹掉 ——
        // 于是任何一次瞬时失败（超时 / 非 JSON / 离线）都会把「运行节点」打回「在线」。
        const role = String(info?.role || "").trim();
        if (!role) return;
        const normalized = normalizeNodeRole(role);
        if (!normalized) return;
        if (!isSelfNodeConnection(n)) learnNodeRole(n.id, normalized);
        // 角色没变就不写 state：探活会反复跑，整表替换一次就够。
        setNodeRoles((prev) => (prev[n.id] === normalized ? prev : { ...prev, [n.id]: normalized }));
      }),
    );
  }, []);

  // 接管资格由服务端按与 transfer create 相同的校验回答；前端自己只看得到
  // role/instanceId，无法知道 relay 凭据是否仍有效。拉取失败时保留空表，
  // UI 回落到旧判据（有 instanceId 即可点），并由 create 的错误兜底。
  const refreshEligibility = React.useCallback(async () => {
    try {
      const list = await fetchTakeoverEligibility();
      setTakeoverEligibility(Object.fromEntries(list.map((item) => [item.id, item])));
    } catch {
      setTakeoverEligibility({});
    }
  }, []);

  const refreshSpin = useRefreshSpin(async () => {
    await onRefreshAll?.();
    await Promise.all([runProbe(), refreshEligibility()]);
  });

  // 订阅节点变化（自己增删改、或别的设备经 WS 改了节点列表都会触发）
  React.useEffect(() => {
    const handler = () => {
      bumpNodesVersion();
      void refreshEligibility();
    };
    window.addEventListener("mindfs:nodes-changed", handler);
    return () => window.removeEventListener("mindfs:nodes-changed", handler);
  }, [refreshEligibility]);

  React.useEffect(() => {
    void runProbe();
    void refreshEligibility();
  }, [runProbe, refreshEligibility]);

  // 外部点击关闭（沿用原 popover 的做法）
  React.useEffect(() => {
    if (embedded) return;
    const handler = (e: MouseEvent) => {
      if (!rootRef.current?.contains(e.target as Node)) onClose();
    };
    document.addEventListener("mousedown", handler);
    return () => document.removeEventListener("mousedown", handler);
  }, [embedded, onClose]);

  const startEdit = (node: NodeConnection) => {
    setEditingId(node.id);
    setDraftName(node.name);
    setDraftUrl(node.url);
    setDraftColor(node.color);
    setError("");
  };

  // 候选地址（新节点、或节点改地址）还没进注册表，appPath 解析不了，只能自己拼。
  // 5s 内拿不到 200 就算不可用——添加和改地址共用这一套校验。
  const probeCandidateUrl = React.useCallback(
    async (normalizedUrl: string): Promise<{ ok: true } | { ok: false; message: string }> => {
      const controller = new AbortController();
      const timer = window.setTimeout(() => controller.abort(), 5000);
      try {
        const res = await fetch(`${normalizedUrl}/api/agents`, { signal: controller.signal });
        if (!res.ok) {
          return { ok: false, message: t("nodeManager.probeFailed", { status: String(res.status) }) };
        }
        return { ok: true };
      } catch (e: unknown) {
        const err = e as Error;
        // abort 是超时；其它基本都是 fetch 的网络层错误（TypeError "Failed to fetch"），
        // 原文不是给人看的，换成可读提示。
        return {
          ok: false,
          message: err?.name === "AbortError" ? t("nodeManager.probeTimeout") : t("nodeManager.probeUnreachable"),
        };
      } finally {
        window.clearTimeout(timer);
      }
    },
    [t],
  );

  const commitEdit = async (node: NodeConnection) => {
    const isSelf = isSelfNodeConnection(node);
    const name = draftName.trim();
    if (!name) return;
    let nextUrl = "";
    if (!isSelf) {
      // 留空 = 只走 relay 兜底（未配直连的边控端本来就只有 relay 通道）。
      // 但清空后必须还有可用基址，否则这条节点会变成没有地址的死行。
      const rawDraft = String(draftUrl || "").trim();
      if (!rawDraft && !node.relayUrl) {
        setError(t("nodeManager.urlInvalid"));
        return;
      }
      if (rawDraft) {
        try {
          nextUrl = normalizeInputUrl(rawDraft);
        } catch {
          setError(t("nodeManager.urlInvalid"));
          return;
        }
      }
      // 改了地址就必须先连得上：连不上不保存，只能取消回退原值
      if (nextUrl !== node.url) {
        if (nextUrl) {
          // 与别的节点同「origin + 前缀」才拦：读取时的去重键就是这两个加起来，同 origin 不同前缀
          // 是两个合法节点（同一台机器挂两个前缀），不能拦。
          const nextKey = nodeBaseKey(nextUrl);
          const clash = getNodes().some(
            (n) => n.id !== node.id && nextKey !== "" && nodeBaseKey(nodeRouteBase(n)) === nextKey,
          );
          if (clash) {
            setError(t("nodeManager.urlExists"));
            return;
          }
          setEditBusy(true);
          const probe = await probeCandidateUrl(nextUrl);
          setEditBusy(false);
          if (!probe.ok) {
            setError(probe.message);
            return;
          }
        }
      }
    }
    try {
      setError("");
      // 本机行的 url 不提交：寻址按当前设备推导（runtime.resolveNodeBaseURL），表里那条
      // 直连网址是给其它设备看的，改了也只会在下次读取时被本机视角顶掉。
      await updateNode(node.id, isSelf ? { name, color: draftColor } : { name, color: draftColor, url: nextUrl });
      setEditingId(null);
    } catch (e: unknown) {
      setError(String((e as Error)?.message || e));
    }
  };

  const handleMove = async (node: NodeConnection, direction: "up" | "down") => {
    try {
      setError("");
      await moveNode(node.id, direction);
    } catch (e: unknown) {
      setError(String((e as Error)?.message || e));
    }
  };

  const handleDelete = async (node: NodeConnection) => {
    if (!await confirmDialog({ message: t("nodeManager.confirmDelete", { name: node.name }), danger: true })) return;
    try {
      setError("");
      await removeNode(node.id);
    } catch (e: unknown) {
      setError(String((e as Error)?.message || e));
    }
  };

  const handleAdd = async () => {
    const name = String(addName || "").trim();
    let normalized = "";
    try {
      normalized = normalizeInputUrl(addUrl);
    } catch {
      setAddError(t("nodeManager.urlInvalid"));
      return;
    }
    if (!name) return;
    setAddBusy(true);
    setAddError("");
    try {
      const probe = await probeCandidateUrl(normalized);
      if (!probe.ok) {
        setAddError(probe.message);
        return;
      }
      const node = await addNode({ name, url: normalized });
      setProbeStatus((prev) => ({ ...prev, [node.id]: "online" }));
      setAddOpen(false);
      setAddName("");
      setAddUrl("");
    } catch (e: unknown) {
      const message = String((e as Error)?.message || e);
      setAddError(message === "node_url_exists" ? t("nodeManager.urlExists") : message);
    } finally {
      setAddBusy(false);
    }
  };

  // 在线但 role=worker 的节点标成「运行节点」而不是「在线」：两者都活着，
  // 区别在于这台机器按配置不提供前端（GET / 是 403）。controller / edge / 未知
  // 探活结果比节点表新；节点表里的 role 是共享控制面的持久事实。
  // 探活键按 node.id 记录，节点表合并后 id 可能变化，所以必须保留表内兜底。
  const nodeRole = (node: NodeConnection): NormalizedNodeRole =>
    normalizeNodeRole(nodeRoles[node.id] || node.role || "");

  // 在线节点都只是「在线」。
  const statusLabel = (node: NodeConnection): { text: string; color: string } => {
    const status = probeStatus[node.id] || "checking";
    if (status === "online") {
      if (isWorkerNodeRole(nodeRole(node))) return { text: t("nodeManager.workerNode"), color: "#16a34a" };
      return { text: t("nodeManager.online"), color: "#16a34a" };
    }
    if (status === "offline") return { text: t("nodeManager.offline"), color: "#dc2626" };
    return { text: t("nodeManager.checking"), color: "var(--text-secondary)" };
  };

  // 名字旁的角色徽标；未知角色不渲染（不猜测）。
  const roleLabel = (node: NodeConnection): { text: string; color: string } | null => {
    const role = nodeRole(node);
    if (role === "controller") return { text: t("nodeManager.roleController"), color: "#2563eb" };
    if (role === "edge") return { text: t("nodeManager.roleEdge"), color: "#7c3aed" };
    if (role === "worker") return { text: t("nodeManager.workerNode"), color: "#16a34a" };
    return null;
  };

  // 接管按钮的可用性以服务端资格为准；接口不可用时退回旧判据。
  const canTakeOver = (node: NodeConnection): boolean => {
    if (isSelfNodeConnection(node)) return false;
    const info = takeoverEligibility[node.id];
    if (!info) return !!String(node.instanceId || "").trim();
    return info.canTakeOver;
  };

  // 不可接管的可读原因。self / 可接管 / 未知都不显示，避免正常行挂噪音。
  const takeoverReason = (node: NodeConnection): string => {
    const info = takeoverEligibility[node.id];
    if (!info || info.canTakeOver || info.reason === "self") return "";
    switch (info.reason) {
      case "no_instance":
        return t("nodeManager.takeoverReasonNoInstance");
      case "unknown_role":
        return t("nodeManager.takeoverReasonUnknownRole");
      case "not_registered":
        return t("nodeManager.takeoverReasonNotRegistered");
      case "controller":
        return t("nodeManager.takeoverReasonController");
      default:
        return "";
    }
  };

  const nodes = getNodes();

  React.useEffect(() => {
    const id = promote?.id;
    if (!id) return;
    let active = true;
    const poll = async () => {
      try {
        const payload = await protectedJSON<{ transfers?: { id: string; state: string }[] }>(
          controlPath(`/api/control-plane/transfer?_=${Date.now()}`),
        );
        if (!active) return;
        const found = (payload.transfers || []).find((item) => item.id === id);
        if (!found) {
          setPromote(null);
          setPromoteError(t("nodeManager.promoteGone"));
          return;
        }
        setPromote((prev) => (prev && prev.id === id ? { ...prev, state: found.state } : prev));
      } catch {
        // 网络抖动保留上一次可见状态，下一轮继续查。
      }
    };
    void poll();
    const timerId = window.setInterval(() => void poll(), 2000);
    return () => {
      active = false;
      window.clearInterval(timerId);
    };
  }, [promote?.id]);

  const startPromote = async (node: NodeConnection) => {
    const instanceId = String(node.instanceId || "").trim();
    const role = nodeRole(node);
    if (!instanceId || (role !== "worker" && role !== "edge")) {
      setPromoteError(t("nodeManager.promoteUnavailable"));
      return;
    }
    // 服务端说不可接管时不要发请求：失败原因已经能在行内读到。
    const eligibility = takeoverEligibility[node.id];
    if (eligibility && !eligibility.canTakeOver) {
      setPromoteError(takeoverReason(node) || t("nodeManager.promoteUnavailable"));
      return;
    }
    const confirmed = await confirmDialog({
      message: t("nodeManager.promoteConfirm", { name: node.name }),
      confirmLabel: t("nodeManager.promote"),
      danger: true,
    });
    if (!confirmed) return;
    setPromoteBusy(true);
    setPromoteError("");
    setPromoteNotice("");
    try {
      const bindings = await protectedJSON<{ bindings?: { account_id?: string }[] }>(
        controlPath("/api/control-plane/bindings"),
      );
      const accountIds = (bindings.bindings || [])
        .map((binding) => String(binding.account_id || "").trim())
        .filter(Boolean);
      const created = await protectedJSON<{ id?: string; state?: string }>(
        controlPath("/api/control-plane/transfer"),
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            to_controller_id: node.name,
            to_instance_id: instanceId,
            target_role: role,
            account_ids: accountIds,
          }),
        },
      );
      if (!created.id) throw new Error("missing transfer id");
      setPromote({ id: created.id, state: created.state || "quiesce", nodeId: node.id });
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  const commitPromote = async () => {
    if (!promote) return;
    setPromoteBusy(true);
    setPromoteError("");
    try {
      await protectedJSON<unknown>(
        controlPath(`/api/control-plane/transfer/${encodeURIComponent(promote.id)}/commit`),
        { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" },
      );
      setPromote(null);
      setPromoteNotice(t("nodeManager.promoteDone"));
      await onRefreshAll?.();
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  const cancelPromote = async () => {
    if (!promote) return;
    setPromoteBusy(true);
    setPromoteError("");
    try {
      await protectedJSON<unknown>(
        controlPath(`/api/control-plane/transfer/${encodeURIComponent(promote.id)}/abort`),
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ reason: "cancelled from node manager" }),
        },
      );
      setPromote(null);
      setPromoteNotice(t("nodeManager.cancelPromote"));
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  return {
    rootRef,
    nodes,
    probeStatus,
    nodeRoles,
    nodeRole,
    roleLabel,
    editingId,
    draftName,
    draftUrl,
    draftColor,
    editBusy,
    addOpen,
    addName,
    addUrl,
    addBusy,
    addError,
    promote,
    promoteBusy,
    promoteError,
    promoteNotice,
    error,
    statusLabel,
    refreshSpin,
    setEditingId,
    setDraftName,
    setDraftUrl,
    setDraftColor,
    setAddOpen,
    setAddName,
    setAddUrl,
    setAddError,
    startEdit,
    commitEdit,
    handleMove,
    handleDelete,
    handleAdd,
    canTakeOver,
    takeoverReason,
    startPromote,
    commitPromote,
    cancelPromote,
  };
}
