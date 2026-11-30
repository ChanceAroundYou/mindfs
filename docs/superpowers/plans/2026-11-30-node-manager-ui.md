# 节点管理页信息层级与按钮一致性改造

> Scope IDs: G-TU（claimed 2026-11-30T07:58Z）

## 目标

「管理节点」弹层的信息层级清晰、文案精简，节点行操作与表单按钮尺寸形态统一，操作图标替代文字箭头与 emoji。

## 范围

- `web/src/components/common/Button.tsx`：新增共享 `Button` / `IconButton`；仓库没有现成通用按钮组件，`@json-render/shadcn` 只提供 render-prop 组件。
- `web/src/components/account/NodeManagerPanel.tsx`：标题行只留刷新图标；节点行按「身份—地址—状态—操作」排布；worker 角色与在线状态不再重复；上移/下移、编辑、删除改为等尺寸图标按钮。
- `web/src/components/account/LocalIdentitySection.tsx`：配置档摘要与角色徽标合并成一行；只列出可切换的非当前配置档。
- `web/src/i18n/locales/{zh-CN,en-US}-workspace.ts`：压缩节点管理与设备身份文案，保留重启、繁忙、固定配置等条件含义。
- `web/src/index.css`：`.mindfs-button` 系列样式，高度 28px、圆角 8px、图标按钮 28px 方形。
- 针对性测试：`web/tests/button-component.test.mjs`；既有 `node-manager-panel.test.mjs`、`local-identity-panel.test.mjs` 继续覆盖角色语义、自节点与身份 API。

## 验收

- 节点行与表单按钮高度、圆角、字号一致；图标按钮有 `aria-label` 与 tooltip；不再出现 `↑` / `↓` 文本箭头。
- 当前配置档只出现一次；worker 的「运行节点」不再同时充当在线状态。
- `npm run typecheck`、目标测试、前端全量测试、`make build-web`、`make check-upstream` 通过。
- 不推送、不部署、不重启任何节点。