import { useState } from "react";
import { useFileOperationActions } from "../../hooks/useFileOperationActions";
import { useI18n } from "../../i18n";
import { InlineEditor } from "../common/InlineEditor";

export function FileNameEditor({root, path, close, refresh}: {
  root: string;
  path: string;
  close: () => void;
  refresh?: () => void | Promise<void>;
}) {
  const { t } = useI18n();
  const [draft, setDraft] = useState(() => path.replace(/\\/g, "/").split("/").pop() || "");
  const { busy, submit } = useFileOperationActions({ root, path, t, onComplete: async () => {
    close();
    await refresh?.();
  }});
  return <InlineEditor value={draft} label={t("fileOperation.rename")} onChange={setDraft}
    onCancel={close} busy={busy} onSave={() => submit("rename", draft)} />;
}
