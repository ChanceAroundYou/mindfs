import { lazy, Suspense } from "react";
import { createRoot } from "react-dom/client";
import "./index.css";
import "./styles/editorControls.css";
import { registerServiceWorker } from "./registerServiceWorker";
import { shouldRegisterServiceWorker } from "./services/platform/runtime";
import { applyAppearanceMode, getAppearanceMode } from "./services/prefs/appearance";
import { Login } from "./components/account/Login";
import { AuthGate } from "./components/account/AuthGate";
import { addNode, getNodes, nodeRouteBase, setActiveNodeId } from "./services/net/nodeRegistry";
import { I18nProvider } from "./i18n";
import { installReloadObserver } from "./services/platform/reloadObserver";
import { installAssetRecoveryHandlers } from "./app/assetRecovery";
import { installShellUpdateGuard } from "./services/platform/shellUpdate";
import { useNativeShellLifecycle } from "./app/useNativeShellLifecycle";

const App = lazy(() => {
  return import("./App").then(({ App }) => {
    // The worker may not control this first visit yet; message its active instance directly.
    if (!import.meta.env.DEV && "serviceWorker" in navigator && shouldRegisterServiceWorker()) {
      window.setTimeout(() => {
        const cacheWorkspace = () => {
          void navigator.serviceWorker.ready.then((registration) => {
            registration.active?.postMessage({ type: "mindfs:cache-workspace" });
          }).catch(() => undefined);
        };
        if (typeof window.requestIdleCallback === "function") {
          window.requestIdleCallback(cacheWorkspace, { timeout: 15000 });
        } else {
          cacheWorkspace();
        }
      }, 8000);
    }
    return { default: App };
  }).catch((error: unknown) => {
    // React handles lazy import rejections itself, so forward them to the existing
    // stale-asset recovery path before rethrowing to React.
    window.dispatchEvent(Object.assign(new Event("unhandledrejection"), { reason: error }));
    throw error;
  });
});

// 先记录启动情况，避免首屏异常导致无法留下重载线索。
installReloadObserver();

applyAppearanceMode();
if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  const syncSystemAppearance = () => {
    if (getAppearanceMode() === "system") applyAppearanceMode("system");
  };
  if (typeof media.addEventListener === "function") {
    media.addEventListener("change", syncSystemAppearance);
  } else {
    media.addListener(syncSystemAppearance);
  }
}

function AppRoot() {
  const { ready, goToLauncher } = useNativeShellLifecycle();

  if (!ready) {
    return (
      <Login
        onOpenNode={async (nodeURL) => {
          try {
            const url = String(nodeURL || "").trim().replace(/\/+$/, "");
            if (!url) return;
            const name = (() => {
              try {
                return new URL(url).hostname;
              } catch {
                return url;
              }
            })();
            const nodes = getNodes();
            const existing = nodes.find((node) => nodeRouteBase(node) === url);
            if (existing) {
              setActiveNodeId(existing.id);
              window.dispatchEvent(new CustomEvent("mindfs:nodes-changed"));
              return;
            }
            const node = await addNode({ name, url });
            setActiveNodeId(node.id);
            window.dispatchEvent(new CustomEvent("mindfs:nodes-changed"));
          } catch {
            window.location.assign(nodeURL);
          }
        }}
      />
    );
  }

  return (
    <AuthGate>
      <Suspense fallback={<div style={{ position: "fixed", inset: 0, background: "var(--mindfs-launcher-bg)" }} />}>
        <App onGoHome={goToLauncher} />
      </Suspense>
    </AuthGate>
  );
}

const container = document.getElementById("root");
if (container) {
  createRoot(container).render(
    <I18nProvider>
      <AppRoot />
    </I18nProvider>,
  );
}

registerServiceWorker();
installAssetRecoveryHandlers();
installShellUpdateGuard();
