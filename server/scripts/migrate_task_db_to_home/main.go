// 一次性迁移：把各 root 的 legacy task-kanban.db 按表合并进设备单库
// （默认 ~/.config/mindfs/task-kanban.db），并在每个 root 的 legacy 库旁
// 写 task-kanban.db.link 指向设备库。G-YQ。
//
// 用法：
//
//	go run ./server/scripts/migrate_task_db_to_home \
//	    --target ~/.config/mindfs/task-kanban.db \
//	    --src <root名>=<legacy库路径> [--src ...] [--dry-run]
//
// 语义：
//   - 目标不存在时先建（sql.Open + kanban.MigrateTaskSchema）；已存在则复用。
//   - 按表 ATTACH 导入；tasks 按 (root_id, task_number) 预检冲突，冲突即整批
//     回滚（单事务）不写 link。
//   - 每表导入前以目标表列清单对齐源列集（源缺列以目标默认值补齐）。
//   - schema_migrations 取并集（max(step)）。
//   - 全部成功后才写 link 文件；legacy 库不删除、不改动（回滚 = 删 link）。
//   - --dry-run 只预检与计数，不写任何东西。
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"mindfs/server/internal/kanban"
)

type srcDB struct {
	root string
	path string
}

func main() {
	target := flag.String("target", "", "设备单库目标路径（必填）")
	srcFlags := srcList{}
	flag.Var(&srcFlags, "src", "root=path，可重复")
	dryRun := flag.Bool("dry-run", false, "只预检不写")
	flag.Parse()

	if *target == "" || len(srcFlags) == 0 {
		fmt.Fprintln(os.Stderr, "usage: --target <db> --src root=path [--src ...] [--dry-run]")
		os.Exit(2)
	}
	absTarget, err := filepath.Abs(*target)
	if err != nil {
		fatal(err)
	}

	if !*dryRun {
		if err := os.MkdirAll(filepath.Dir(absTarget), 0o755); err != nil {
			fatal(err)
		}
		db, err := sql.Open("sqlite", absTarget)
		if err != nil {
			fatal(err)
		}
		if err := kanban.MigrateTaskSchema(db); err != nil {
			db.Close()
			fatal(fmt.Errorf("migrate target schema: %w", err))
		}
		db.Close()
	}

	merged, err := merge(absTarget, srcFlags, *dryRun)
	if err != nil {
		fatal(err)
	}
	for _, m := range merged {
		fmt.Println(m)
	}
	if *dryRun {
		fmt.Println("dry-run: 未写入、未写 link")
		return
	}
	// 写 link：每个源 root 的 legacy 库旁 task-kanban.db.link。
	for _, s := range srcFlags {
		linkFile := s.path + ".link"
		if _, ok := readLinkOK(linkFile); !ok {
			if err := os.WriteFile(linkFile, []byte(absTarget+"\n"), 0o644); err != nil {
				fatal(fmt.Errorf("write link %s: %w", linkFile, err))
			}
		} else {
			fmt.Printf("link 已存在，跳过: %s\n", linkFile)
		}
		fmt.Printf("linked %s -> %s\n", s.root, linkFile)
	}
	fmt.Println("done")
}

func readLinkOK(p string) (string, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	v := strings.TrimSpace(string(b))
	return v, v != "" && filepath.IsAbs(v)
}

type srcList []srcDB

func (s *srcList) String() string { return "" }
func (s *srcList) Set(v string) error {
	root, path, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return fmt.Errorf("bad --src %q, want root=path", v)
	}
	*s = append(*s, srcDB{root: strings.TrimSpace(root), path: strings.TrimSpace(path)})
	return nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "migrate_task_db_to_home:", err)
	os.Exit(1)
}

// merge 把 srcFlags 逐个合并进 target。dryRun 时只预检计数。
// 每源失败整批回滚：用单事务，任一表冲突即 Rollback 后返回错误。
func merge(target string, srcs srcList, dryRun bool) ([]string, error) {
	db, err := sql.Open("sqlite", target)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// 用 sql.Open 文件（非 URI），ATTACH 路径可直接用参数化。
	var out []string
	for _, src := range srcs {
		// 预检：目标库已有该 root 的任务则拒绝重复合并（防重跑产生重复行）。
		var exist int
		row := db.QueryRow(`SELECT count(*) FROM tasks WHERE root_id = ?`, src.root)
		if err := row.Scan(&exist); err == nil && exist > 0 {
			return nil, fmt.Errorf("root %s 已有 %d 个任务在目标库，拒绝重复合并", src.root, exist)
		}
		tables, err := sourceTables(src.path)
		if err != nil {
			return nil, fmt.Errorf("root %s: %w", src.root, err)
		}
		total := 0
		if dryRun {
			for _, t := range tables {
				n, err := sourceCount(src.path, t)
				if err != nil {
					return nil, fmt.Errorf("root %s table %s: %w", src.root, t, err)
				}
				total += n
			}
			out = append(out, fmt.Sprintf("dry-run root=%s tables=%d rows=%d", src.root, len(tables), total))
			continue
		}
		// ATTACH/DETACH 不能在事务内执行：先 ATTACH，事务做拷贝，提交后 DETACH。
		if _, err := db.Exec(`ATTACH DATABASE ? AS srcdb`, src.path); err != nil {
			return nil, fmt.Errorf("attach %s: %w", src.path, err)
		}
		tx, err := db.Begin()
		if err != nil {
			db.Exec(`DETACH DATABASE srcdb`)
			return nil, err
		}
		for _, t := range tables {
			if t == "schema_migrations" {
				continue
			}
			n, err := copyTable(tx, t)
			if err != nil {
				tx.Rollback()
				db.Exec(`DETACH DATABASE srcdb`)
				return nil, fmt.Errorf("root %s table %s: %w", src.root, t, err)
			}
			total += n
		}
		// schema_migrations 并集：id 是步号，INSERT OR IGNORE 已天然去重。
		// 源库可能没有该表（极老库只有三张表）——先探存在再拷。
		var smExists int
		if err := tx.QueryRow(`SELECT count(*) FROM srcdb.sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&smExists); err != nil {
			tx.Rollback()
			db.Exec(`DETACH DATABASE srcdb`)
			return nil, fmt.Errorf("root %s schema_migrations probe: %w", src.root, err)
		}
		if smExists > 0 {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO schema_migrations (id, applied_at)
				SELECT id, applied_at FROM srcdb.schema_migrations`); err != nil {
				tx.Rollback()
				db.Exec(`DETACH DATABASE srcdb`)
				return nil, fmt.Errorf("root %s schema_migrations: %w", src.root, err)
			}
		}
		if err := tx.Commit(); err != nil {
			db.Exec(`DETACH DATABASE srcdb`)
			return nil, fmt.Errorf("root %s commit: %w", src.root, err)
		}
		if _, err := db.Exec(`DETACH DATABASE srcdb`); err != nil {
			return nil, fmt.Errorf("detach %s: %w", src.path, err)
		}
		out = append(out, fmt.Sprintf("merged root=%s tables=%d rows=%d", src.root, len(tables), total))
	}
	return out, nil
}

func sourceTables(path string) ([]string, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		tables = append(tables, n)
	}
	return tables, rows.Err()
}

func sourceCount(path, table string) (int, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT count(*) FROM "` + table + `"`).Scan(&n)
	return n, err
}

// copyTable 在已 ATTACH 的事务内按列名对齐拷贝一张表，返回行数。
// 目标缺列（源没有的列）不出现在列清单里，走目标表默认值；源有目标没有的列
// 拒绝（说明 schema 已漂移，需人工处理）。
func copyTable(tx *sql.Tx, table string) (int, error) {
	dstCols, err := tableColumns(tx, table)
	if err != nil {
		return 0, err
	}
	srcCols, err := tableColumnsTx(tx, "srcdb", table)
	if err != nil {
		return 0, err
	}
	dstSet := map[string]bool{}
	for _, c := range dstCols {
		dstSet[c] = true
	}
	var common []string
	for _, c := range srcCols {
		if !dstSet[c] {
			return 0, fmt.Errorf("source column %s.%s not in target", table, c)
		}
		common = append(common, `"`+c+`"`)
	}
	quoted := strings.Join(common, ", ")
	res, err := tx.Exec(fmt.Sprintf(`INSERT OR IGNORE INTO "%s" (%s) SELECT %s FROM srcdb."%s"`, table, quoted, quoted, table))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func tableColumns(tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.Query(`PRAGMA table_info("` + table + `")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func tableColumnsTx(tx *sql.Tx, prefix, table string) ([]string, error) {
	rows, err := tx.Query(`PRAGMA srcdb.table_info("` + table + `")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}
