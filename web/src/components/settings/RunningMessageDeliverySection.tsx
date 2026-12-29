import { useState } from "react";
import { useI18n } from "../../i18n";
import { loadChatAutoAppendPreference, persistChatAutoAppendPreference } from "../../shared/chatQueuePreference";
import { SectionTitle, ToggleRow } from "./SettingsShared";

export function RunningMessageDeliverySection() {
  const { t } = useI18n();
  const [autoAppend, setAutoAppend] = useState(loadChatAutoAppendPreference);
  const label = t("settings.sessionAutoAppend");
  return <>
    <SectionTitle title={t("settings.runningMessageDelivery")} description={t("settings.sessionAutoAppendDescription")} />
    <ToggleRow label={label} checked={autoAppend} onChange={(enabled) => {
      setAutoAppend(enabled);
      persistChatAutoAppendPreference(enabled);
    }} />
  </>;
}
