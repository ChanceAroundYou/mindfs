# 新建任务默认标题 · 验证证据

- 产品提交：`290953c9f8bb8adce4b80b0b7fe59251ba4e5144`
  - `feat(web): 新建任务默认标题从首条留言生成 (Scope: G-LZ)`
- 验证时间：2026-12-10 08:40 +08:00
- 工作区：`/home/xiaokubao/projects/mindfs`；验证前 `git status --short` 为空。
- 证据提交：本文件所在提交（文件已登记在 `G-A` 的 `files` 中）。

## 门禁结果

| # | 命令 | 结果 | 关键计数 / 输出 |
|---|---|---|---|
| 1 | `cd web && npm run typecheck` | 通过（exit 0） | `tsc --noEmit -p tsconfig.json`，无错误输出 |
| 2 | `cd web && npm test` | 通过（exit 0） | Test Files：353 passed / 5 skipped（358）；Tests：1315 passed / 6 skipped（1321）；耗时 92.75s |
| 3 | `make check-upstream`（仓库根） | 通过（exit 0） | baseline `9ab957221ee275820e7990017d9283f9fff16509`；557 组；3500 个 delta 文件被完整覆盖 |

## 复现命令

```bash
cd /home/xiaokubao/projects/mindfs/web
npm run typecheck
npm test

cd /home/xiaokubao/projects/mindfs
make check-upstream
```

注意：`make check-upstream` 必须在仓库根执行；在 `web/` 下直接执行会得到 `No rule to make target 'check-upstream'`。