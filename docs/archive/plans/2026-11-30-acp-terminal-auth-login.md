# ACP terminal auth 桥接：在 UI 内完成 Antigravity 设备码登录

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TY（claimed 2026-11-30T09:09Z）

## Context

Codex 的 `/login` 走 codex-go-sdk 的 `account/login/start`（`chatgptDeviceCode`），SDK 直接返回结构化的 `verificationUrl` / `userCode`，MindFS 将其转成 `login_notice` 事件并在当前会话卡片展示。Antigravity 的 `agy acp --login` 是官方 ACP `terminal` 认证：客户端声明 `auth.terminal=true` 后，agy 在 `initialize` 中广告 `terminal-login`（`args:["--login"]`），URL/code 只出现在子进程终端输出里，ACP `AuthenticateResponse` 没有这两个字段。上一轮 G-TW 只在错误面板显示命令并提供复制，用户已明确要求改成 UI 内设备码登录。

## 范围与边界

- 同时支持 Linux 本机与 Windows `pc` 边控端。
- 账号条件：个人 Google 账号，走 OAuth 授权码粘贴流程；不处理企业账号 / API key / agent platform。
- 实机核对（2026-12-01）：`agy acp --login` 打印授权链接后提示 “Then paste the authorization code, or the full URL of the page you land on, and press Enter:”，从 stdin 读一行后自行换 token 并退出；它不是设备码流程，终端里没有 user code。
- 不建凭证保险库、不自建 OAuth 客户端、不读取或导出任何现有凭证、不代为登录、不重启服务或部署。
- 不把设备码登录扩展到除 `antigravity` 外的 agent。
- Windows 使用 ConPTY 优先；不可用时以管道捕获文本作为回退，并明确限制。

## 实施

1. **ACP 握手与能力缓存**
   - `server/internal/agent/acp/process_lifecycle.go` 的 `acpClientCapabilities` 对 `antigravity` 设置 `Auth.Terminal=true`，其他 agent 保持原样。
   - `Process` 缓存 `initialize` 返回的 `AuthMethods`，提供只读访问器，供登录入口校验 `terminal-login` 是否存在。

2. **设备码登录桥接**
   - 新增 `server/internal/agent/acp/login_terminal.go` 与平台文件 `login_terminal_unix.go` / `login_terminal_windows.go`，用已有 `github.com/creack/pty` 在 Unix 启动 `agy acp --login`，Windows 用 ConPTY（或管道回退）启动同一命令。
   - 从 PTY 输出解析授权 URL 与“等待粘贴授权码”提示，逐条 emit `types.LoginNotice`（status `running` / `success` / `error`），复用现有 `login_notice` WS 事件与会话登录卡片。
   - 提示出现后设置 `InputRequired=true`，并在 `parse` 早退，避免把用户授权码的终端回显当成 user code。
   - 新增 `session.login_input` WS 请求（`login_id` + `input`），经 `Pool.SubmitLoginInput` → `acp.SubmitTerminalLoginInput` 写回子进程 stdin/pty；输入只做单行、非空、≤8192 校验，不记录、不落盘。
   - Unix 写 pty master；Windows 用 `cmd.StdinPipe()`（无 PTY，回退为管道文本）。
   - 前端在登录卡片渲染 `LoginCodeInput`，提交后通过 `sessionService.submitLoginInput` 发送。
   - 登录进程成功退出后通过 Runtime 关闭并移除该 agent 的旧 ACP 进程，下一次会话开启自然重新 `initialize` 握手；失败时保留旧进程并 emit 错误状态。
   - `session.LoginDeviceCode(ctx)` 实现设备码登录接口。

3. **按 agent 分派 `/login`**
   - `server/internal/api/usecase/session_command_shell.go` 把 `codexDeviceCodeLoginSession` 扩为通用 `deviceCodeLoginSession`，Codex 与 ACP session 各自实现。
   - `web/src/components/action/ActionBar.tsx` 的 `handleAgentLogin` 不再硬编码 Codex，按传入 agent 调 `/login`；`AgentSelectorErrorBanner` 对 Antigravity 显示“登录”按钮而非仅复制命令。
   - 保留 i18n 新键，补充 Windows / Antigravity 登录提示文案。

4. **定制登记与测试**
   - 新 Scope 由 `scripts/scope-id claim` 分配；在 `docs/upstream-customizations.yaml` 登记文件、症状、原因、边界、针对性测试与锚点。
   - Go 测试覆盖能力广告、authMethods 缓存、URL/code 解析、授权码写回（Unix pty 与 Windows StdinPipe）、成功关闭进程；web 契约测试覆盖 `session.login_input` 全链路、登录卡片渲染条件与按 agent 分派。
   - Windows 路径给出可执行验证路径：在 `pc` 上 `schtasks /run /tn mindfs` 后通过 UI 触发登录，检查计划任务 stdout/stderr 与会话卡片；已知限制写入计划与报告。

## 验证

- `go test ./server/internal/agent/acp/... ./server/internal/api/usecase/...`
- `npm run typecheck`、相关 vitest 测试、`make check-upstream`（提交后）。
- 真实 `agy acp --login` 的 URL/提示文本已在 2026-12-01 用 pty 复现确认；完整登录仍需用户在实机粘贴授权码。
- 不执行 `make test-web` 全量等非相关门禁，除非本次修改触发。