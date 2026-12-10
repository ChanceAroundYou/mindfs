/**
 * 全局浮层层级（portal 到 document.body 的那些）。
 *
 * 这些浮层都是 body 的直接子节点，彼此只靠 z-index 排序。这里给出一条唯一的
 * 大小关系，别在组件里再写魔法数字：
 *
 *   panel < settings < dialog < notice < toast < popover
 *
 * 设置页是整页浮层，必须被确认框 / 提示 / 更新弹窗盖住；反过来它自己的内容
 * （下拉菜单等）走 popover 层。
 *
 * 注意：设置页 overlay 的 1100 写在 SettingsPageShell.css 里（CSS 不能 import TS），
 * `web/tests/overlay-layers.test.mjs` 会钉住两边一致。
 */
export const Z_LAYER = {
  /** 侧栏 / 会话面板等页面级浮层。 */
  panel: 1000,
  /** 设置页整页浮层。 */
  settings: 1100,
  /** 确认 / 输入 / 提示等阻塞式对话框。 */
  dialog: 1200,
  /** 顶部常驻通知条。 */
  notice: 1250,
  /** 轻量 toast，必须能压住对话框。 */
  toast: 1300,
  /** 贴着控件弹出的菜单 / 下拉，需高于所属页面浮层。 */
  popover: 10000,
} as const;