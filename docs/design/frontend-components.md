# MindFS 前端组件索引

进入 `web` 后运行 `npm run ui:gallery`。预览页位于默认开发地址的 `/mindfs/gallery/`，可切换 light、dark、meadow 和 moss。页面直接导入生产组件，使用本地样例数据。工作台与看板展示相同的三项任务，便于核对密度、节点色和状态表达。

## 从哪里复用

以下路径相对 `web/src`。遇到第二处相同实现时先找同域组件。跨域 UI 放在 `components/common`，纯函数放在 `shared`，跨域交互放在 `hooks`。

| 需求 | 入口 | 页面保留的职责 |
| --- | --- | --- |
| 颜色、间距、圆角、控件高度 | `styles/tokens.css`、`styles/theme*.css` | 状态文字用 `--status-*-text`，标记用 `--status-*`，危险操作背景用 `--danger-fill`。节点色表达归属 |
| 操作与图标 | `components/common/Button`、`ActionIcons`、`ChevronIcon`、`iconPaths`、`components/agent/AgentIcon` | 选择语义、可访问名称和触控范围。共享 SVG 路径允许不同的描边和尺寸 |
| 菜单 | `components/common/Select`、`hooks/useAnchoredMenuPosition`、`shared/styles` | 挂到 body 的菜单按可视区域翻转和限高。会话行内菜单受滚动祖先裁剪，使用 `sessionListStyles` |
| 请求缩减、内存及配额 | `components/agent/AgentStatusChip`、`AgentStatusDialog`、`quotaStyles` | 各提供方计算用量、可执行操作和忙碌态。弹窗与图片、图表共用 `hooks/usePreviewDialog` |
| 会话列表 | `components/session/SessionListRow`、`sessionListShared` | 单项目搜索保留平铺顺序。多项目传入节点、项目和分组作用域。外部会话保留独立行 |
| 任务卡及主控 | `components/task/TaskCardRows`、`taskStyles`、`ManagedTaskList`、`components/workspace/WorkspaceTaskRow` | 工作台依靠分区表达状态，完整卡保留操作，主控只显示一两行任务摘要 |
| 任务输入 | `components/task/TaskComposerControls`、`TaskComposerAttachments` | 入口决定项目、立即执行、工作树、校验和发送。未指定模型等设置继续继承 |
| 文件与 Git | `components/file/Breadcrumbs`、`shared/relatedSessions`、`hooks/useResponsive` | 目录可改根名称，文件和差异保留末段及自身操作。宽度 768px 进入桌面布局 |
| 工作树 | `hooks/useBranchLoader`、`shared/branchRequests`、`shared/finishWorktreeMessage` | 请求传入目标节点，关闭或切换时作废旧响应。实际拆除由实时通知反馈 |
| 大编辑器 | `components/common/deferredView`、`components/task/DeferredWorkflowCanvas`、`components/file/FileEditor` | 父层持有编辑状态。按需执行编辑器，登录后由离线缓存准备静态依赖 |

## 如何检查

- `npm run ui:audit` 扫描 TS 与 TSX 的语法树。跨文件相同的函数体、JSX 内联样式对象、SVG 字面路径达到 240、180、32 个字符时测试失败。匹配会折叠空白，变量改名、不同的写法及短片段仍需人工判断。小型布局声明和简单线段允许就近保留。
- `python3 gallery/browser.py` 需要 Playwright Chromium 和 esbuild。脚本在 390px 和 1280px 下检查四套主题、菜单边界、对话框焦点、项目切换、状态文字对比度和画布请求失败后的重试。截图写入 `node_modules/.cache/gallery/`。
- `npm run typecheck`、`node_modules/.bin/tsc -p gallery` 和 `npm test` 检查业务代码、样例与回归。修改主题时审阅 CSS 变动和截图，再同步 `tests/css-entry-hub.test.mjs` 中的拼接指纹。
- `npm run verify:startup` 以生产依赖图计算静态 JS 的 gzip 合计。入口与 App 重叠的块只计一次。App 上限 763300 字节，入口与 App 合计上限 906223 字节。此指标反映启动脚本体积，登录后会为离线使用额外缓存两个编辑器。
- 在默认部署前缀下运行 `npm run build -- --outDir node_modules/.cache/preview/mindfs`，再运行 `python3 gallery/offline.py node_modules/.cache/preview`。脚本仅对本地静态构建注册 Service Worker，检查登录前后缓存边界及断网打开页面。
