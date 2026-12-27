import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { I18nProvider, translateNow } from "../src/i18n";
import { MaintenanceBody } from "../src/components/session/SessionMaintenancePanel";
import type { SessionMaintenanceController } from "../src/hooks/useSessionMaintenance";

const target = { sessionKey: "session-123", sessionName: "Project router" };
const entry = {
  session_key: target.sessionKey, session_name: target.sessionName,
  project_name: "mindfs", agent: "codex", bytes: 151_000_000,
  lines: 2, runtime_missing: false, image_bytes: 4_300_000,
};
const preview = { path: "a", images: 28, image_bytes: 4_300_000, reclaimed_bytes: 4_300_000 };
function render(patch: Partial<SessionMaintenanceController> = {}) {
  const control = {
    target, report: { sessions: [entry], scanned: 1 }, busy: null, lastClean: [], ...patch,
  } as SessionMaintenanceController;
  return renderToStaticMarkup(React.createElement(I18nProvider, null, React.createElement(MaintenanceBody, { control })));
}
const visible = (html: string) => html.replace(/<details[^>]*>(<summary.*?<\/summary>).*?<\/details>/gs, "$1");

test("initial view keeps session identity and exactly one primary action", () => {
  const html = render();
  expect(visible(html)).toContain(target.sessionName);
  expect(visible(html)).not.toContain(target.sessionKey);
  expect(html).toContain(target.sessionKey);
  expect(visible(html)).not.toContain(translateNow("sessionMaintenance.purgeEmpty"));
  expect(visible(html)).toContain(translateNow("sessionMaintenance.rescue.preview"));
  expect(html).not.toContain(translateNow("sessionMaintenance.rescue.apply"));
});

test("preview shows size once, only a nonempty preview permits rescue", () => {
  const html = visible(render({ rescuePreview: [preview] }));
  expect(html.match(/4\.3 MB/g)).toHaveLength(1);
  expect(html).toContain("28");
  expect(html).toContain(translateNow("sessionMaintenance.rescue.apply"));
  expect(render({ rescuePreview: [] })).not.toContain(translateNow("sessionMaintenance.rescue.apply"));
  const running = render({ target: { ...target, running: true }, rescuePreview: [preview] });
  expect(running).not.toContain(translateNow("sessionMaintenance.rescue.apply"));
});

test("restore replaces the rescue result, blocked diagnostics offer no destructive action", () => {
  const rescued = { rescueResult: [{ ...preview, backup_path: "/dir/a.bak" }] };
  expect(render(rescued)).toContain(translateNow("sessionMaintenance.rescue.restore"));
  expect(render({ ...rescued, restoreResult: [{ path: "a", backup_path: "a.bak", restored_bytes: 50 }] }))
    .not.toContain(translateNow("sessionMaintenance.rescue.restore"));
  const blocked = render({ report: { scanned: 1, sessions: [{ ...entry, unsupported: "unavailable" }] } });
  expect(blocked).not.toContain(translateNow("sessionMaintenance.purgeEmpty"));
  expect(blocked).not.toContain(translateNow("sessionMaintenance.rescue.preview"));
});

test("preview describes only the material that will be replaced", () => {
  const images = visible(render({ rescuePreview: [preview] }));
  expect(images).toContain(translateNow("sessionMaintenance.rescue.imagesHint"));
  const attachments = visible(render({ rescuePreview: [{ path: "a", attachments: 3, reclaimed_bytes: 1000 }] }));
  expect(attachments).toContain(translateNow("sessionMaintenance.rescue.attachmentsHint"));
  expect(attachments).not.toContain(translateNow("sessionMaintenance.rescue.imagesHint"));
  expect(visible(render({ rescuePreview: [] }))).toContain(translateNow("sessionMaintenance.rescue.previewAgain"));
});
