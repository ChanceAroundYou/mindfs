import type { I18nContextValue } from "../../i18n";
import { useNativeCompact } from "./useNativeCompact";
import { SectionTitle, ToggleRow } from "./SettingsShared";

export function NativeCompactSection({ t, nodeId }: { t: I18nContextValue["t"]; nodeId?: string | null }) {
  const { selectedNode, nodeName, state, current, save } = useNativeCompact(nodeId);
  return <>
    <SectionTitle title={t("contextSaving.title")} description={t("nativeCompact.description", { node: nodeName || selectedNode })} />
    <div className="settings-rows">
      <ToggleRow label={t("nativeCompact.setting")} checked={current && state.enabled && state.available} disabled={!current || state.busy || !state.available} onChange={enabled => void save(enabled)} />
    </div>
    {current && !state.busy && !state.available && !state.error ? <p>{t("nativeCompact.unavailable")}</p> : null}
    {current && state.error ? <p role="alert">{t("nativeCompact.error", { error: state.error })}</p> : null}
  </>;
}
