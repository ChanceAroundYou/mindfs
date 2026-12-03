// source-map 的 MODULES 分片：`src/**/*.css`。
//
// 两个入口样式表已按职责拆成 partial，入口本身只剩 @import。测试仍按**逻辑路径**
// （`src/index.css` / `src/components/settings/SettingsPage.css`）断言选择器与变量，
// 所以这里把入口映射成「入口 + 全部 partial」，读取时按 import 顺序拼接 —— 与浏览器
// 实际看到的级联顺序一致。拆分样式表时只改这张表，测试不动。

export const CSS_MODULES = {
  "src/index.css": [
    "src/index.css",
    "src/styles/tokens.css",
    "src/styles/fontScale.css",
    "src/styles/motion.css",
    "src/styles/gitChrome.css",
    "src/styles/themeDark.css",
    "src/styles/themeMeadow.css",
    "src/styles/themeMoss.css",
    "src/styles/shell.css",
    "src/styles/mobileShell.css",
    "src/styles/markdown.css",
    "src/styles/scrollbars.css",
    "src/styles/documentPreview.css",
    "src/styles/taskDetail.css",
    "src/styles/buttons.css",
  ],
  "src/components/settings/SettingsPage.css": [
    "src/components/settings/SettingsPage.css",
    "src/components/settings/SettingsPageShell.css",
    "src/components/settings/SettingsPageSections.css",
    "src/components/settings/SettingsPageControls.css",
    "src/components/settings/SettingsPageResponsive.css",
  ],
};
