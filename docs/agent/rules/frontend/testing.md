# 测试规范（长期规则）

- 前端测试统一由 Vitest 运行，支持 `.test.ts` 与 `.test.mjs`；`npm test` 是唯一前端测试入口。
  不保留 Node `node:test` 兼容 lane 或独立的第二测试运行器。
- **新复用件必须带测试**：新进 `shared/` 的函数、新通用组件，同批加入 `web/tests/` 中的 Vitest 测试；
  存量补测见 `TODO.md`。
- **命名规范测试**：`web/tests/naming-convention.test.mjs` 扫描 `src/` 并以 AST 校验独立组件/hook 入口的主符号命名、`.ts` 无 JSX、`.tsx` 有 JSX、Utils/Helpers 后缀语义及类型/样式文件命名。职责模块允许多个相关导出，不按“无同名 export”判违规。
- 后端测试放在 `server/` 对应包的 `*_test.go`，通过 `make test` 运行。

## 运行隔离

Vitest 默认复用线程，每个文件使用独立的 VM 上下文。依赖 Node 模块加载器或跨上下文严格原型比较的文件，在 `web/vitest.config.ts` 的 `poolMatchGlobs` 中单列为 `forks`。诊断环境差异可用 `npm test -- --pool=forks` 对照。渲染测试把大型静态依赖放在模块顶层导入，避免把首次编译耗时计入单条交互断言。

## 测试命令

```bash
cd web && npm test        # 前端 Vitest 测试
make test                 # 后端 Go 测试
```
