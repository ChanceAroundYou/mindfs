# e2e/ · 前端运行时冒烟测试（Playwright + pytest）

给 `App.tsx` 这类巨文件的拆分当**安全网**：只断言「用户真的能看见 / 点得到」，
不断言实现细节 —— 拆分挪代码不会误报，真拆坏了才会红。

> 本目录跑的是**隔离实例**（自己的账户表/项目/会话库）。要对着**线上**那个产物
> 做复现和验收，用 [`live/`](live/README.md)——两者不可互相替代，线上装的是旧 bundle
> 时只有后者能看出来。

**刻意不进常规门禁**（`npm test` / `check-upstream`），单独命令跑。

## 跑法

```bash
# 完整跑（先按 /mindfs 前缀构建 dist，再编译后端、起服务、跑 e2e/ 下全部 pytest 套件；
# 其中 test_task_prompt_cards_iso.py / test_session_hygiene.py 要先起 scripts/mindfs-iso.sh）
.venv/bin/python -m pytest e2e/ -v -p no:cacheprovider

# 迭代时复用已有 dist（快很多；dist 必须是 VITE_MIND_FS_BASE=/mindfs 构建的）
E2E_SKIP_BUILD=1 .venv/bin/python -m pytest e2e/ -v -p no:cacheprovider

# 看夹具里的 print 输出
... -s
```

正常跑法会按干净的 Web Git tree、Node 版本和 `/mindfs` 前缀复用当前工作树的 `web/dist`；
源码有未提交修改、存在额外 Vite 环境输入或产物指纹不匹配时才重建。显式设置
`E2E_SKIP_BUILD=1` 仍可强制复用已有产物。

依赖：仓库根的 `.venv`（`e2e/requirements.txt`：Playwright 1.61.0 + pytest 9.1.1）：

```bash
uv venv --python 3.12 .venv
uv pip install --python .venv/bin/python -r e2e/requirements.txt
.venv/bin/python -m playwright install chromium   # 首次才需要
```

**不要借外部 venv，也不要用 `npx playwright`**：playwright 与 Chromium revision 绑死
（1.61.0 ↔ chromium-1228），借来的那份被谁升一次就全体失效，且症状是超时而非报错。

## 隔离设计（不碰真实机器状态）

| 维度 | 做法 |
|---|---|
| 配置目录 | `XDG_CONFIG_HOME` 指向 pytest 临时目录 → 后端用一份全新账户表 / 项目表 / 会话库，不读也不写真实的 `~/.config/mindfs` |
| 测试账号 | `e2e_test` / `e2e-temp-7Kx9Qm2!`（`TEST_USER`），只在隔离配置目录里由 `POST /api/users` 创建，随临时目录一起销毁，与任何真实账户无关 |
| 端口 | 随机空闲端口。**绝不绑 7331** —— 那是本机真实 mindfs 服务 |
| 前端产物 | 后端用 `MINDFS_STATIC_DIR` 直接服务 `web/dist`，跑的就是生产产物 |
| 部署前缀 | 后端编译期注入 `-X mindfs/internal/deploy.Prefix=/mindfs`，与 dist 的 `VITE_MIND_FS_BASE=/mindfs` 一致，否则 `/mindfs/assets/...` 全部 404 |

**为什么不用 vite dev server**：本机 7331 被真实服务占着，而 `web/vite.config.ts` 的代理目标硬编码 7331。
走「后端直接服务 dist」既不用改主配置、也不碰真实服务。

**多账户分区**：前端所有数据面请求都会附 `user=<当前账户 id>`
（`web/src/services/net/base.ts` 的 `withAccountUser`）。所以用 API 造数据时必须打同一个分区
（`user_query` fixture），否则界面上什么都看不到。

## 冒烟套件（`test_app_smoke.py`，10 个用例）

| 用例 | 钉住什么 |
|---|---|
| `test_app_boots_to_workspace` | 登录后主工作区渲染出来（不是白屏） |
| `test_main_view_switcher_present` | 主视图切换器存在 |
| `test_project_tree_lists_seeded_files` | 项目列表 + 临时项目的目录/文件都在树里 |
| `test_project_tabs_present` | 项目面板页签（Files / git / Worktrees / Related files） |
| `test_open_file_renders_content` | 点文件 → 查看器真的把内容取回来渲染 |
| `test_view_switcher_switches_to_chat` | 切到 Chat → 会话输入框出现 |
| `test_view_switcher_switches_to_board` | 切到 Board → 看板挂载且没崩 |
| `test_view_switcher_round_trips` | Workspace → Files → Workspace 来回切 |
| `test_session_sidebar_present` | 会话侧栏 + 搜索按钮 |
| `test_sidebar_collapse_round_trip` | 左侧栏折叠/展开来回切 |

### 场景套件（同样由 `pytest e2e/` 收集）

| 套件 | 覆盖 |
|---|---|
| `test_task_detail_*` / `test_task_ghost_card.py` | 任务详情面板几何与动作、终态按钮、卡片不残留 |
| `test_task_composer_*.py` | 任务输入框的 `@` 候选、粘贴图片、Enter 行为与候选菜单几何 |
| `test_mindfs_archive.py` | 归档 → 工作台隐藏 → 取消归档 |
| `test_conversation_task.py` / `test_compact_footer.py` | 对话式任务、压缩页脚 |
| `test_workflow_authoring.py` | 工作流编辑器：AI 起草 → 校验 → 应用 |
| `test_image_zoom_and_file_refresh.py` / `test_session_list_time_refresh.py` / `test_workspace_project_toggle.py` | 图片缩放与文件刷新、会话列表时间、项目头折叠 |

### 独立脚本 / 隔离实例套件

`test_task_router_*.py` 是 Router / 工作流的隔离验收脚本：打 `scripts/mindfs-iso.sh` 起的实例
（真实模型），各自带 `--base/--user/--root` 参数或读环境变量，按文件头注释单独跑
（`test_task_router_coordinate_common.py` 与 `test_task_router_coordinate_fixtures.py` 是共用夹具，不是独立脚本）。

另有两条虽然会被 `pytest e2e/` 收集，但同样要求隔离实例（自带 `agents.json`、能跑真实 Agent），
跑之前先 `bash scripts/mindfs-iso.sh start`，否则会失败：

| 套件 | 覆盖 |
|---|---|
| `test_task_prompt_cards_iso.py` | HumanGate 停住与统一审批卡、Agent 提问的会话侧真值（见下节） |
| `test_session_hygiene.py` | 超长会话提示三档 + 真触发一次 harness 压缩（真调模型） |

选择器口径：优先 `data-onboarding`（引导浮层锚点，属对外可观测契约）和 aria-label，
避开 class 名与内部 DOM 结构。

**刻意不做「每个用例重载页面」**：用例之间改用应用内导航复位（见下）。

### 任务对话卡（独立实例套件）

`test_task_prompt_cards_iso.py` 不走本目录的 conftest 后端——那套后端没有
`-agent-config`，跑不了真实 Agent。它打的是 `scripts/mindfs-iso.sh start` 起的实例
（自带 `agents.json`、端口 7431、前缀 `/mindfs`），数据准备走该实例的 HTTP API：

```bash
bash scripts/mindfs-iso.sh start
.venv/bin/python -m pytest e2e/test_task_prompt_cards_iso.py -v -p no:cacheprovider
bash scripts/mindfs-iso.sh stop
```

| 用例 | 钉住什么 |
|---|---|
| `test_human_gate_parks_node_and_web_approval_card` | Gate 停住契约：节点停 pending+awaiting_approval、审批真值 = 任务投影里的 workflow_gate 待答；Web 统一审批卡（TaskPendingAskCard，source=workflow_gate）渲染并可真实 approve（统一 answer 端点放行 gate）；composer 不再被审批阻塞——普通留言照发但不代替审批；任务停 pending；旧审批端点 404 且不改状态 |
| `test_human_gate_legacy_endpoint_retired_without_side_effects` | 纯 API：旧 `/human-gate` 端点已退役（404）且无副作用——节点仍停住、审批待答仍在、任务不被取消；Web 侧审批驱动由上一用例钉住 |
| `test_real_agent_question_surfaces_in_session_not_task_card` | 真实 Claude 调 AskUserQuestion：真值是会话进入 awaiting_answer（GET /api/sessions），不投影进任务待答；composer 等待期间保持可用，cancel 后收口。任务卡提问面只服务 Router ask_user 待答，其 REST 往返由 `test_task_router_r0.py` S3 钉住 |

真实 Agent 用例继承隔离实例的 Claude 默认模型；若该模型在当前代理上限流，
用例会带 `agent_reply` 的 429 正文立即失败，换模型（隔离实例 preferences 的
`agents.claude.model`）后再跑。

## 已知上游问题（非本分支引入）

**视图交互 + 页面重载累积 8~9 次后，Go 后端整体失去响应**（连 `/api/auth/status` 都超时）。

- 复现：循环「`page.goto` + 点 Board tab」，第 9 次左右后端僵死；直接 HTTP 循环打
  `/api/tasks/overview` 则 20 次全 200 —— 是**视图交互 + 重载**的组合触发。
- 归属：**上游既存 bug**。`git diff --name-only f0f6f85..HEAD` 显示 task-35 只动
  `web/src`、`web/tests`、`web/package.json`、文档、`Makefile`，**零后端文件**。
- 影响：本套件因此**不做 per-test 重载**，改用应用内导航复位（`_show(page, name)`）。
  若将来要加「每用例全新页面」的用例，需先修这个后端问题。

## 维护提示

- 新增用例：优先用 `data-onboarding` / aria-label 选择器；需要新数据就加 fixture。
- 夹具改动要同时考虑「会不会引入页面重载」—— 那是撞上已知上游 bug 的最快路径。
- 本目录**不登记进 `check-upstream`**（不是 fork 定制，是本地验证工具），
  但已登记进 G-BA 门禁的 `files`，避免 delta 覆盖检查变红。
