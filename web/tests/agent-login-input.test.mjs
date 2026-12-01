import assert from "node:assert/strict";
import { readFileSync } from "./source-map-fs.mjs";
import { test } from "vitest";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

test("antigravity terminal login accepts the pasted authorization code end to end", () => {
  const outboundBuilder = read("../src/services/session/sessionOutbound.ts");
  const outbound = read("../src/services/session/sessionConnectionOutbound.ts");
  const manager = read("../src/services/session/sessionConnectionManager.ts");
  const service = read("../src/services/session/sessionService.ts");
  const realtime = read("../src/app/realtimeWsSlashCommandHandlers.ts");
  const appSession = read("../src/app/appSession.ts");
  const viewerTypes = read("../src/components/session/sessionViewerTypes.ts");
  const input = read("../src/app/LoginCodeInput.tsx");
  const sessionCard = read("../src/components/session/SessionViewerSlashCommandResult.tsx");
  const rootCard = read("../src/app/renderRootSlashCommandResultHelpers.tsx");
  const en = read("../src/i18n/locales/en-US-sessions.ts");
  const zh = read("../src/i18n/locales/zh-CN-sessions.ts");

  assert.match(outboundBuilder, /export function buildLoginInputMessage\(/);
  assert.match(outboundBuilder, /type: "session\.login_input"/);
  assert.match(outboundBuilder, /login_id: loginId/);
  assert.match(outbound, /async submitLoginInput\(loginId: string, input: string\)/);
  assert.match(manager, /submitLoginInput\(\.\.\.args: Parameters<SessionConnectionOutbound\["submitLoginInput"\]>\)/);
  assert.match(service, /async submitLoginInput\(loginId: string, input: string\)/);

  assert.match(realtime, /inputRequired:/);
  assert.match(appSession, /inputRequired\?: boolean;/);
  assert.match(viewerTypes, /inputRequired\?: boolean;/);

  assert.match(input, /sessionService\.submitLoginInput\(loginId, code\)/);
  assert.doesNotMatch(input, /console\.(log|info|debug)\([^)]*code/, "the authorization code must never be logged");

  // The login card must render for terminal auth too (URL but no device user code).
  assert.match(sessionCard, /loginNotice\?\.userCode \|\| loginNotice\?\.verificationUrl/);
  assert.match(sessionCard, /<LoginCodeInput loginId=\{loginNotice\.loginId\} \/>/);
  assert.match(rootCard, /loginNotice\?\.userCode \|\| loginNotice\?\.verificationUrl/);
  assert.match(rootCard, /<LoginCodeInput loginId=\{loginNotice\.loginId\} \/>/);

  for (const source of [en, zh]) {
    for (const key of [
      "session.loginCodePrompt",
      "session.loginCodePlaceholder",
      "session.loginCodeSubmit",
      "session.loginCodeSubmitting",
      "session.loginCodeSubmitted",
      "session.loginCodeSubmitFailed",
    ]) {
      assert.ok(source.includes(`"${key}"`), `missing ${key}`);
    }
  }
});

test("antigravity login bypasses the session agent guard and wires stdin on both platforms", () => {
  const usecase = read("../../server/internal/api/usecase/session_command_shell.go");
  const event = read("../../server/internal/agent/types/event.go");
  const terminal = read("../../server/internal/agent/acp/login_terminal.go");
  const unix = read("../../server/internal/agent/acp/login_terminal_unix.go");
  const windows = read("../../server/internal/agent/acp/login_terminal_windows.go");
  const pool = read("../../server/internal/agent/pool_login.go");
  const dispatch = read("../../server/internal/api/ws_upgrade.go");
  const handler = read("../../server/internal/api/ws_session_login_input.go");

  assert.match(usecase, /func isStandaloneAgentLogin\(command, agentName string\) bool/);
  assert.match(usecase, /allowsTransientSlashCommandOnSession\(current, command, agentName\)/);
  assert.match(event, /InputRequired bool/);
  assert.match(terminal, /SubmitTerminalLoginInput\(loginID, input string\) error/);
  assert.match(terminal, /InputRequired:   progress\.InputRequired && state == "running"/);
  assert.match(unix, /ptmx\.Write\(\[\]byte\(line \+ "\\n"\)\)/);
  assert.match(windows, /cmd\.StdinPipe\(\)/);
  assert.match(pool, /func \(p \*Pool\) SubmitLoginInput\(loginID, input string\) error/);
  assert.match(dispatch, /case "session\.login_input":/);
  assert.match(handler, /pool\.SubmitLoginInput\(loginID, input\)/);
});