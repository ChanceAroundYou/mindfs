import { useEffect, useState } from "react";
import { sessionService } from "../services/session";
import { useI18n } from "../i18n/index";
import { reportError } from "../services/net/error";

/**
 * 终端登录（Antigravity `agy acp --login`）等待授权码时的输入框。
 * 提交的授权码只经 `session.login_input` 写回子进程 stdin，不落盘、不记日志。
 */
export function LoginCodeInput({ loginId }: { loginId?: string }) {
  const { t } = useI18n();
  const [value, setValue] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [submitted, setSubmitted] = useState(false);

  useEffect(() => {
    setValue("");
    setSubmitting(false);
    setSubmitted(false);
  }, [loginId]);

  if (!loginId) {
    return null;
  }

  const submit = async () => {
    const code = value.trim();
    if (!code || submitting) {
      return;
    }
    setSubmitting(true);
    try {
      const ok = await sessionService.submitLoginInput(loginId, code);
      if (!ok) {
        reportError("network.disconnected", t("session.loginCodeSubmitFailed"));
        return;
      }
      setValue("");
      setSubmitted(true);
    } finally {
      setSubmitting(false);
    }
  };

  if (submitted) {
    return (
      <div style={{ fontSize: "12px", color: "var(--text-secondary)" }}>
        {t("session.loginCodeSubmitted")}
      </div>
    );
  }

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
      style={{ display: "flex", flexDirection: "column", gap: "6px", minWidth: 0 }}
    >
      <div style={{ fontSize: "12px", color: "var(--text-secondary)" }}>
        {t("session.loginCodePrompt")}
      </div>
      <div style={{ display: "flex", gap: "8px", flexWrap: "wrap", minWidth: 0 }}>
        <input
          type="text"
          value={value}
          onChange={(event) => setValue(event.target.value)}
          placeholder={t("session.loginCodePlaceholder")}
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          style={{
            flex: "1 1 220px",
            minWidth: 0,
            padding: "6px 8px",
            border: "1px solid rgba(148,163,184,0.45)",
            borderRadius: "6px",
            background: "var(--content-bg, transparent)",
            color: "var(--text-primary)",
            fontSize: "13px",
          }}
        />
        <button
          type="submit"
          disabled={!value.trim() || submitting}
          style={{
            padding: "6px 12px",
            border: "none",
            borderRadius: "6px",
            background: "var(--accent)",
            color: "#fff",
            fontSize: "13px",
            cursor: value.trim() && !submitting ? "pointer" : "default",
            opacity: value.trim() && !submitting ? 1 : 0.6,
          }}
        >
          {submitting ? t("session.loginCodeSubmitting") : t("session.loginCodeSubmit")}
        </button>
      </div>
    </form>
  );
}