package kanban

import (
	"log"
	"strconv"
	"strings"
)

// 破坏性升级（2026-12-17 Runflow 改造）的遗留记录处置清单。迁移只新增不删除：
//
//	遗留家族            处置                                说明
//	Drafts             折叠进 Workflows（草稿优先于版本）    原记录保留作档案
//	Versions           每个 workflow 取最新 vN 折叠          版本链不再可见，原记录保留
//	Proposals          保留原样 + 计数报告                   发布提案无新契约对应物
//	Tombstones         保留原样 + 计数报告                   删除记录属遗留同步语义
//	Meta / NextSeq      原样保留                             新契约继续使用的元数据
//	不可转换条目        跳过 + 计数报告                       例如缺 workflow_id 的版本
//	Run 历史            TaskStore 侧补 workflow_id           见 backfillWorkflowRunIDs
//
// 任何未来物理删除须另行确认具体范围；本迁移不删任何记录。

const canonicalWorkflowSchemaVersion = 1

type workflowMigrationReport struct {
	Converted      int
	Unconvertible  int
	ProposalsKept  int
	TombstonesKept int
}

// migrateWorkflowFile 把遗留 Draft/Version 折叠成 Workflows 表。纯内存变换：
// 不触碰遗留 map，失败面只有「 marker 未写就返回」——调用方（loadLocked）在
// 变换成功后才 saveLocked，写失败时文件保持原样（原子）。
func migrateWorkflowFile(f *workflowFile) workflowMigrationReport {
	var report workflowMigrationReport

	// 每个 workflow 的最新版本（vN 最大者）；缺 workflow_id 的条目不可转换。
	latest := map[string]*WorkflowVersion{}
	for _, v := range f.Versions {
		if v == nil || strings.TrimSpace(v.WorkflowID) == "" {
			report.Unconvertible++
			continue
		}
		if cur := latest[v.WorkflowID]; cur == nil || versionSequence(v.Version) > versionSequence(cur.Version) {
			latest[v.WorkflowID] = v
		}
	}

	ids := map[string]bool{}
	for _, d := range f.Drafts {
		if d == nil || strings.TrimSpace(d.WorkflowID) == "" {
			report.Unconvertible++
			continue
		}
		ids[d.WorkflowID] = true
	}
	for id := range latest {
		ids[id] = true
	}

	workflows := map[string]*Workflow{}
	for _, w := range f.Workflows {
		if w != nil {
			workflows[w.ID] = w
		}
	}
	for id := range ids {
		d, v := f.Drafts[id], latest[id]
		name := id
		if meta := f.Meta[id]; meta != nil && strings.TrimSpace(meta.Name) != "" {
			name = meta.Name
		}
		w := &Workflow{ID: id, Name: name, Revision: "r1"}
		if v != nil {
			w.Graph = cloneGraph(v.Graph)
			w.Parameters = cloneWorkflowParameters(v.Parameters)
			w.Author = v.Author
			w.UpdatedAt = v.PublishedAt
		}
		if d != nil {
			// 草稿是更新的工作副本：覆盖已发布版本。
			w.Graph = cloneGraph(d.Graph)
			w.Parameters = cloneWorkflowParameters(d.Parameters)
			w.Author = d.Author
			w.UpdatedAt = d.UpdatedAt
		}
		workflows[id] = w
		report.Converted++
	}

	f.Workflows = workflows
	f.SchemaVersion = canonicalWorkflowSchemaVersion
	report.ProposalsKept = len(f.Proposals)
	report.TombstonesKept = len(f.Deleted)
	return report
}

func (s *WorkflowStore) migrateIfNeededLocked(f *workflowFile) error {
	report := migrateWorkflowFile(f)
	log.Printf("[workflow] 迁移到 Workflow/Runflow 契约：converted=%d unconvertible=%d preserved(proposals=%d tombstones=%d)",
		report.Converted, report.Unconvertible, report.ProposalsKept, report.TombstonesKept)
	if err := s.saveLocked(f); err != nil {
		return err
	}
	return nil
}

// versionSequence 解析 "wfID:vN" 的 N；解析失败返回 -1（排序时垫底）。
func versionSequence(version string) int {
	idx := strings.LastIndex(version, ":v")
	if idx < 0 {
		return -1
	}
	n, err := strconv.Atoi(version[idx+2:])
	if err != nil {
		return -1
	}
	return n
}

func cloneWorkflowParameters(params []WorkflowParameter) []WorkflowParameter {
	if params == nil {
		return nil
	}
	out := make([]WorkflowParameter, len(params))
	copy(out, params)
	return out
}
