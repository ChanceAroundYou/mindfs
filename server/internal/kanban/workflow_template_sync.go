package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// syncCanonicalWorkflow 把一次遗留发布镜像到 canonical Workflow 存储（保留历史
// Draft/Version 合约，同时让 ListAvailable/GetWorkflow/新运行入口都能发现它）。
//
// 幂等：规范化内容与元数据都没变时直接返回，不推进 revision、不更新时间、不重写
// 文件——重复迁移/重放不能产生字节增长或制造新的修订。
func syncCanonicalWorkflow(ctx context.Context, store *WorkflowStore, id, name, author string, graph WorkflowDefinition, params []WorkflowParameter, meta *WorkflowMeta) (Workflow, error) {
	_ = ctx
	if store == nil {
		return Workflow{}, errors.New("workflow control-plane store unavailable")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Workflow{}, errors.New("workflow id required")
	}
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return Workflow{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = id
	}
	params = filterWorkflowParametersReferencedByGraph(cloneWorkflowParameters(params), graph)
	if err := validateWorkflowParameterBindings(graph, params, "workflow sync"); err != nil {
		return Workflow{}, err
	}
	if meta != nil {
		if err := ValidateWorkflowScope(meta.Scope); err != nil {
			return Workflow{}, err
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	f, err := store.loadLocked()
	if err != nil {
		return Workflow{}, err
	}
	if meta != nil {
		if err := rejectWorkflowScopePromotionLocked(f, id, meta.Scope); err != nil {
			return Workflow{}, err
		}
	}
	w, exists := f.Workflows[id]
	now := store.nowT()
	canonicalSame := false
	if exists && w != nil {
		graphSame, gerr := sameWorkflowJSON(w.Graph, graph)
		paramsSame, perr := sameWorkflowJSON(w.Parameters, params)
		canonicalSame = gerr == nil && perr == nil &&
			w.Name == name && w.Author == author && graphSame && paramsSame
	}
	if !exists || !canonicalSame {
		seq := 1
		if exists {
			seq = f.NextSeq[id]
			if w != nil {
				if prev := workflowCanonicalRevisionSeq(w.Revision); prev > seq {
					seq = prev
				}
			}
			seq++
			if seq < 1 {
				seq = 1
			}
		}
		if !exists || w == nil {
			w = &Workflow{ID: id}
		}
		w.Name = name
		w.Revision = fmt.Sprintf("r%d", seq)
		w.Graph = cloneGraph(graph)
		w.Parameters = cloneWorkflowParameters(params)
		w.Author = author
		w.UpdatedAt = now
		f.Workflows[id] = w
		f.NextSeq[id] = seq
	}
	var wantedMeta *WorkflowMeta
	if meta != nil {
		wantedMeta = normalizeWorkflowMeta(meta, id, name, w.Parameters)
	} else if old := f.Meta[id]; old != nil {
		updated := copyWorkflowMeta(old)
		updated.Name = name
		updated.Parameters = cloneWorkflowParameters(w.Parameters)
		wantedMeta = updated
	}
	oldMeta := f.Meta[id]
	metaSame := (oldMeta == nil && wantedMeta == nil)
	if oldMeta != nil && wantedMeta != nil {
		same, merr := sameWorkflowJSON(*oldMeta, *wantedMeta)
		metaSame = merr == nil && same
	}
	if !canonicalSame || !metaSame {
		if wantedMeta != nil {
			f.Meta[id] = wantedMeta
		}
		if err := store.saveLocked(f); err != nil {
			return Workflow{}, err
		}
	}
	return *w, nil
}
