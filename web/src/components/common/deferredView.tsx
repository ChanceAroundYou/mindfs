import { lazy, Suspense, useState, type ComponentType } from "react";
import { useI18n } from "../../i18n";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { AsyncStateMessage } from "./AsyncStateMessage";
import { Button } from "./Button";

type Feature = "CodeTextEditor" | "WorkflowCanvas" | "TaskBoardView" | "WorkflowDraftEditor" | "FileTreePanel" | "SessionSheet" | "SessionViewer";

// Chromium remembers failed module URLs for the life of the document.
// Retry only a hashed sibling of this bundle, never a URL supplied by a view.
function failedChunk(error: unknown, feature: Feature): URL | undefined {
  if (!(error instanceof TypeError)) return;
  const match = error.message.match(/(?:dynamically imported module: |module script failed: )([^\s]+)$/i);
  if (!match) return;
  let url: URL;
  try { url = new URL(match[1]); } catch { return; }
  const base = new URL(".", import.meta.url);
  const file = url.pathname.slice(base.pathname.length);
  if (url.origin !== base.origin || !url.pathname.startsWith(base.pathname) ||
      !new RegExp("^" + feature + "-[a-zA-Z0-9_-]+\\.js$").test(file)) return;
  return url;
}

export function deferredView<P extends object>(feature: Feature, load: () => Promise<ComponentType<P>>) {
  let failed: URL | undefined;
  let retries = 0;
  const create = () => lazy(async () => {
    try {
      if (!failed) return { default: await load() };
      const url = new URL(failed);
      url.searchParams.set("retry", String(++retries));
      const bundle = await import(/* @vite-ignore */ url.href);
      // Rollup can wrap a dynamic module in a namespace when it shares a chunk.
      const namespace = Object.values(bundle).find((value: any) => value?.[feature]) as any;
      const view = bundle[feature] ?? namespace?.[feature];
      if (!view) throw new Error("Missing deferred view export " + feature);
      return { default: view as ComponentType<P> };
    } catch (error) {
      failed = failedChunk(error, feature);
      throw error;
    }
  });
  let current = create();
  return function Deferred(props: P) {
    const { t } = useI18n();
    const [attempt, setAttempt] = useState({ View: current, key: 0 });
    const View = attempt.View;
    const retry = () => {
      current = create();
      setAttempt({ View: current, key: attempt.key + 1 });
    };
    return (
      <ErrorBoundary key={attempt.key} fallback={
        <AsyncStateMessage kind="error">
          {t("common.loadingFailed")} <Button type="button" onClick={retry}>{t("common.retry")}</Button>
        </AsyncStateMessage>
      }>
        <Suspense fallback={<AsyncStateMessage kind="loading">{t("common.loading")}</AsyncStateMessage>}>
          <View {...props} />
        </Suspense>
      </ErrorBoundary>
    );
  };
}
