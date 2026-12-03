import { APP_DOCUMENT_TITLE, AppProps, CHILD_SESSION_PAGE_SIZE, ManagedRootPayload, SESSION_PAGE_SIZE } from "./app/appMisc";
import { useAppViewComposition } from "./app/useAppViewComposition";
import { useAppDomainLayer } from "./app/useAppDomainLayer";
import { useAppSessionLayer } from "./app/useAppSessionLayer";
import { useAppStateLayer } from "./app/useAppStateLayer";
import { useBackgroundPush } from "./app/useBackgroundPush";
import { AppRootView } from "./app/AppRootView";

export function App({ onGoHome }: AppProps) {
  // 网页版的后台提醒只走 Web Push（标签页冻结后页面内的轮询与提示音都不执行）。
  useBackgroundPush();
  // 分层聚合：状态/ref → 会话域 → 领域接线 → 视图组合。
  // 每一层的入参都 100% 由前序层的返回值覆盖（已用 tsc 实测，零缺口），所以入参直接展开；
  // 出参按域打包给 AppRootView，不再把四层交叉成它的直接 props。
  const l1 = useAppStateLayer({});
  const l2 = useAppSessionLayer({ ...l1 });
  const l3 = useAppDomainLayer({ ...l1, ...l2 });
  const l4 = useAppViewComposition({ ...l1, ...l2, ...l3 });
  return <AppRootView onGoHome={onGoHome} state={l1} session={l2} domain={l3} view={l4} />;
}
