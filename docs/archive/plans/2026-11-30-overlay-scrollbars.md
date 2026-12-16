# 滚动条统一改为不占空间的自动隐藏浮动条

> **ARCHIVED — 历史执行记录**：本文只作执行/设计证据，不是当前指令或状态来源。Active 计划由 `docs/plans/` 目录内容决定，完成台账见 [PLAN_HISTORY.md](../../plans/PLAN_HISTORY.md)。

> Scope IDs: G-TT（claimed 2026-11-30T06:43Z）

## 目标

侧栏与全局所有滚动容器不再让原生滚动条占用布局宽度；原生滚动条隐藏，滚动时显示一条浮在内容上的细拇指，停止滚动后自动淡出。右侧会话列表是本次首要修复对象。

## 范围

- `index.css`：全局隐藏原生滚动条（WebKit 伪元素宽度 0、标准属性 `scrollbar-width: none`），保留 `FloatingScroll` 自绘拇指的样式钩子。
- `SessionList.tsx` / `MultiProjectSessionList.tsx`：会话列表滚动容器改用 `FloatingScroll`。
- `FloatingScroll.tsx`：必要时补充横向滚动支持，供其他横向滚动容器复用。
- `docs/upstream-customizations.yaml`：登记本组定制、边界与针对性测试。
- 针对性前端测试：钉住全局隐藏规则、会话列表使用 FloatingScroll、浮动拇指自动隐藏。

## 验收

- 右侧会话列表宽度不再随滚动条出现/消失而变化；滚动条不占布局空间。
- 滚动时可见浮动拇指，停止后自动淡出；原生滚动条在所有滚动容器中不可见。
- typecheck、目标测试、前端全量测试、`make check-upstream` 通过。
- 不推送、不部署、不重启服务。