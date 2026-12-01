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
	tasks, err := store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		return err
	}
	var failures []error
	ambiguousSessions := map[string]bool{}
	for _, task := range tasks {
		runs, err := store.ListWorkflowRunsForTask(ctx, task.ID)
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
			for _, sessionKey := range sessions {
				ambiguous, checked := ambiguousSessions[sessionKey]
				if !checked {
					runIDs, ownershipErr := store.WorkflowRunIDsByNodeSessionKey(ctx, sessionKey)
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
				blocks, err := reader.ReadCompletedToolCalls(ctx, rootID, sessionKey)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				for _, block := range blocks {
					turnID, callID := strings.TrimSpace(block.TurnID), strings.TrimSpace(block.CallID)
					if turnID == "" || callID == "" || strings.TrimSpace(block.Status) != "complete" {
						continue
					}
					if _, nodeErr := store.WorkflowNodeRunBySessionKeyForRun(ctx, run.ID, sessionKey); errors.Is(nodeErr, ErrWorkflowNodeRunNotFound) {
						continue
					} else if nodeErr != nil {
						failures = append(failures, nodeErr)
						continue
					}
					if err := s.recordRouterActivityStepForRun(ctx, rootID, sessionKey, turnID, "tool:"+callID, RouterStepKindTool, 0, block.Title, run.ID); err != nil {
						failures = append(failures, err)
						continue
					}
					if !routerReplayWriteKind(block.Kind) {
						continue
					}
					for _, path := range block.Paths {
						path = strings.TrimSpace(path)
						if path == "" {
							continue
						}
						if err := s.recordRouterActivityStepForRun(ctx, rootID, sessionKey, turnID, "file:"+path, RouterStepKindFile, 0, block.Title, run.ID); err != nil {
							failures = append(failures, err)
						}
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
