package kanban

import (
	"context"
	"errors"
	"strings"
)

func (s *Service) replayCompletedToolSteps(ctx context.Context, rootID string, store *TaskStore) error {
	reader := s.routerToolCallReplayReader()
	if reader == nil {
		return nil
	}
	tasks, err := store.ListTasks(ctx, ListTasksOptions{ExcludeArchived: true})
	if err != nil {
		return err
	}
	var failures []error
	ambiguousSessions := map[string]bool{}
	for _, task := range tasks {
		// 写入时也会检查任务状态。先过滤，避免为已结束的任务解析全部历史转录。
		if isTerminalStatus(task.Status) {
			continue
		}
		runs, err := store.ListRunflowsForTask(ctx, task.ID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, run := range runs {
			sessions, err := store.RunSessionKeys(ctx, run.ID)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			var existing map[string]bool
			for _, sessionKey := range sessions {
				ambiguous, checked := ambiguousSessions[sessionKey]
				if !checked {
					runIDs, ownershipErr := store.RunflowIDsByNodeSessionKey(ctx, sessionKey)
					if ownershipErr != nil {
						failures = append(failures, ownershipErr)
						continue
					}
					if len(runIDs) == 0 {
						continue
					}
					ambiguous = len(runIDs) != 1
					ambiguousSessions[sessionKey] = ambiguous
				}
				if ambiguous {
					continue
				}
				if _, nodeErr := store.RunflowNodeBySessionKeyForRun(ctx, run.ID, sessionKey); errors.Is(nodeErr, ErrRunflowNodeNotFound) {
					continue
				} else if nodeErr != nil {
					failures = append(failures, nodeErr)
					continue
				}
				blocks, err := reader.ReadCompletedToolCalls(ctx, rootID, sessionKey)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				if len(blocks) == 0 {
					continue
				}
				if existing == nil {
					existing, err = store.replayedStepKeys(ctx, task.ID, run.ID)
					if err != nil {
						// 预读失败仍走原有幂等写入，避免跳过整轮恢复。
						failures = append(failures, err)
						existing = make(map[string]bool)
					}
				}
				for _, block := range blocks {
					turnID, callID := strings.TrimSpace(block.TurnID), strings.TrimSpace(block.CallID)
					if turnID == "" || callID == "" || strings.TrimSpace(block.Status) != "complete" {
						continue
					}
					record := func(stepID string, kind RouterStepKind) {
						key := routerEventStorageKey(RouterEvent{TaskID: task.ID, RunID: run.ID, Kind: RouterEventStepObserved, InstanceKey: stepID, TurnID: turnID, StepID: stepID})
						if existing[key] {
							return
						}
						if err := s.recordRouterActivityStepForRun(ctx, rootID, sessionKey, turnID, stepID, kind, 0, block.Title, run.ID); err != nil {
							failures = append(failures, err)
						}
					}
					record("tool:"+callID, RouterStepKindTool)
					if !routerReplayWriteKind(block.Kind) {
						continue
					}
					for _, path := range block.Paths {
						path = strings.TrimSpace(path)
						if path == "" {
							continue
						}
						record("file:"+path, RouterStepKindFile)
					}
				}
			}
		}
	}
	return errors.Join(failures...)
}

func routerReplayWriteKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "edit", "delete", "move":
		return true
	default:
		return false
	}
}

// 只缓存本次回放中一个 Run 的键。数据库唯一约束仍负责并发去重。
func (s *TaskStore) replayedStepKeys(ctx context.Context, taskID, runID string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT unique_key FROM router_events WHERE task_id=? AND run_id=? AND kind=?`, taskID, runID, RouterEventStepObserved)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make(map[string]bool)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys[key] = true
	}
	return keys, rows.Err()
}
