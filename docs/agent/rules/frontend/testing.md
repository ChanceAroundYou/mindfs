# 测试规范（长期规则）

- 前端测试统一由 Vitest 运行，支持 `.test.ts` 与 `.test.mjs`；`npm test` 是唯一前端测试入口。
  不保留 Node `node:test` 兼容 lane 或独立的第二测试运行器。
- **新复用件必须带测试**：新进 `shared/` 的函数、新通用组件，同批加入 `web/tests/` 中的 Vitest 测试；
  存量补测见 `TODO.md`。
- **命名规范测试**：`web/tests/naming-convention.test.mjs` 扫描 `src/` 并以 AST 校验独立组件/hook 入口的主符号命名、`.ts` 无 JSX、`.tsx` 有 JSX、Utils/Helpers 后缀语义及类型/样式文件命名。职责模块允许多个相关导出，不按“无同名 export”判违规。
- 后端测试放在 `server/` 对应包的 `*_test.go`，通过 `make test` 运行。

## 运行隔离

Vitest 默认复用 VM 线程池，每个文件使用独立上下文。19 个只读源码拆分守卫、整树命名规则与 UI 复用审计合并在 `source-architecture-contracts.test.mjs`，共享文件上下文和命名测试的源码/AST 缓存，原测试模块和各自断言仍由分组入口加载。依赖 Node 模块加载器或跨上下文严格原型比较的文件，在 `web/vitest.config.ts` 的 `poolMatchGlobs` 中单列为 `forks`；glob 以 `webRoot` 绝对路径匹配。诊断环境差异可用 `npm test -- --pool=forks` 对照。渲染测试把大型静态依赖放在模块顶层导入，避免把首次编译耗时计入单条交互断言。

`make web-deps` 会复用同仓库中清单与已安装锁记录完全匹配的 worktree 依赖；没有匹配安装时明确提示执行 `npm ci`，不会自动下载。主树保留唯一已验证安装，二级工作树只接受软连接；发现私有 `node_modules` 时停止并报告，不替换或删除在用目录。Vite 与 Vitest 缓存写入各自 worktree 的 `web/.vite`，依赖目录可以安全共享。`make dev-web`、`make build-web`、web 测试和 E2E web 构建都会先检查依赖。

## 测试命令

```bash
cd web && npm test        # 前端 Vitest 测试
make test-all             # 并行完整 Go + Web 门禁
make test-web-changed     # 仅测试文件变更时筛选 Vitest；源码等变更跑完整 Web 门禁，默认 BASE=origin/main
make test                 # 后端 Go 测试
```

普通前端测试默认跳过 6 个外部依赖用例。五个隔离实例用例由 `MINDFS_E2E=1` 启用，
其中 stream 所有权用 shell 会话，其余调用真实模型。跨节点路由用例由 `MIND_FS_E2E=1`
启用，需要 Playwright、浏览器和两个在线节点。显式启用后缺依赖应报错，不能静默跳过。
启用前按 `scripts/mindfs-iso.sh` 检查隔离实例和成本，涉及真实节点时按 `e2e/live/` 的
约定检查环境。旧消息跳转后的尾部渲染尚缺真实浏览器覆盖，标为单独的 `todo`，
不计入六项有运行条件的用例。

`make test-web-changed` 只在改动限于现有 `web/tests/*.test.ts` / `*.test.mjs` 文件时
使用 Vitest 的 `--changed` 依赖图。测试大量通过 `fs.readFileSync` 读取源码，Vitest
无法从模块图推出这些动态文件依赖；Web 源码、测试读取器、配置、依赖清单或新加测试文件
变化时，回退完整 typecheck + Vitest。`server/`、`cli/`、`internal/`、`scripts/`、`docs/`、
`e2e/`、`.claude/`、`.github/` 和根构建契约变更则运行跨仓库契约测试组，包含直接读取这些
路径及按 Go 包读取源码的测试。
