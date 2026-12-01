package kanban

import (
	"fmt"
	"sort"
)

// RouterRunProjection is a compact, rebuildable view of one logical Run.
// The event ledger remains the source of truth. This view only keeps links and
// execution metadata needed by diagnostics and the task timeline.
type RouterRunProjection struct {
	RunID    string                   `json:"run_id"`
	TaskID   string                   `json:"task_id"`
	Status   string                   `json:"status"`
	Segments []RouterExecutionSegment `json:"segments"`
	Turns    []RouterAgentTurn        `json:"turns"`
	Steps    []RouterStep             `json:"steps"`
}

// RouterStep 是按 TurnID+StepID 聚合的稳定步骤视图；事件本身仍是账本真相。
type RouterStep struct {
	StepID   string         `json:"step_id"`
	TurnID   string         `json:"turn_id"`
	Kind     RouterStepKind `json:"kind"`
	Seq      int            `json:"seq"`
	EventIDs []string       `json:"event_ids"`
}

type RouterExecutionSegment struct {
	ID      string   `json:"id"`
	NodeID  string   `json:"node_id"`
	Agent   string   `json:"agent,omitempty"`
	Harness string   `json:"harness,omitempty"`
	Model   string   `json:"model,omitempty"`
	Status  string   `json:"status"`
	TurnIDs []string `json:"turn_ids"`
}

type RouterAgentTurn struct {
	ID               string   `json:"id"`
	ParentTurnID     string   `json:"parent_turn_id,omitempty"`
	ParentEventID    string   `json:"parent_event_id,omitempty"`
	ExecutionSegment string   `json:"execution_segment"`
	Agent            string   `json:"agent,omitempty"`
	Harness          string   `json:"harness,omitempty"`
	Model            string   `json:"model,omitempty"`
	Status           string   `json:"status"`
	EventIDs         []string `json:"event_ids"`
}

// ProjectRouterRun rebuilds a projection from events. Repeated event IDs are
// ignored so retrying a projection is deterministic.
func ProjectRouterRun(events []RouterEvent) (RouterRunProjection, error) {
	projection := RouterRunProjection{}
	seen := make(map[string]struct{}, len(events))
	segments := make(map[string]*RouterExecutionSegment)
	turns := make(map[string]*RouterAgentTurn)
	steps := make(map[string]*RouterStep)
	stepOrder := make(map[string]int)
	stepConflicts := make(map[string]struct{})
	parentTurns := make(map[string]string)
	ordered := append([]RouterEvent(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].CreatedAt.Before(ordered[j].CreatedAt)
	})
	for _, ev := range ordered {
		if ev.ID == "" {
			return RouterRunProjection{}, fmt.Errorf("projection event requires id")
		}
		if _, ok := seen[ev.ID]; ok {
			continue
		}
		seen[ev.ID] = struct{}{}
		if projection.RunID == "" {
			projection.RunID, projection.TaskID = ev.RunID, ev.TaskID
		} else if ev.RunID != projection.RunID || ev.TaskID != projection.TaskID {
			return RouterRunProjection{}, fmt.Errorf("events span runs %q/%q or tasks %q/%q", projection.RunID, ev.RunID, projection.TaskID, ev.TaskID)
		}
		if ev.Status == RouterEventFailed || ev.Kind == RouterEventRunFailed {
			projection.Status = RouterEventFailed
		} else if ev.Kind == RouterEventRunSettled && projection.Status == "" {
			projection.Status = RouterEventDone
		}
		segmentID := ev.ExecutionSegment
		if segmentID == "" {
			segmentID = ev.NodeID
		}
		if segmentID != "" {
			segment := segments[segmentID]
			if segment == nil {
				segment = &RouterExecutionSegment{ID: segmentID, NodeID: ev.NodeID, Agent: ev.Agent, Harness: ev.Harness, Model: ev.Model}
				segments[segmentID] = segment
			}
			if ev.Status == RouterEventFailed {
				segment.Status = RouterEventFailed
			} else if segment.Status == "" && ev.Kind == RouterEventRunSettled {
				segment.Status = RouterEventDone
			}
		}
		if ev.TurnID == "" {
			continue
		}
		// Step 身份是 TurnID+StepID；旧事件（无 ID/类型）与未知类型不建 Step。
		if ev.StepID != "" && knownRouterStepKind(ev.StepKind) {
			key := ev.TurnID + "\x00" + ev.StepID
			step := steps[key]
			if step == nil {
				step = &RouterStep{StepID: ev.StepID, TurnID: ev.TurnID, Kind: ev.StepKind}
				steps[key] = step
				stepOrder[key] = len(stepOrder)
			}
			if step.Kind != ev.StepKind {
				stepConflicts[key] = struct{}{}
			}
			if ev.StepSeq > 0 {
				if step.Seq <= 0 {
					step.Seq = ev.StepSeq
				} else if step.Seq != ev.StepSeq {
					stepConflicts[key] = struct{}{}
				}
			}
			step.EventIDs = append(step.EventIDs, ev.ID)
		}
		// 父子关系单独收一遍：父 Turn 的事件可能晚于子事件到达，最后再回填。
		// 未知父不建占位 Turn，也不报错——账本里只保留原始关系。
		if parentTurns[ev.TurnID] == "" && ev.ParentTurnID != "" {
			parentTurns[ev.TurnID] = ev.ParentTurnID
		}
		turn := turns[ev.TurnID]
		if turn == nil {
			turn = &RouterAgentTurn{ID: ev.TurnID, ParentEventID: ev.ParentEventID, ExecutionSegment: segmentID, Agent: ev.Agent, Harness: ev.Harness, Model: ev.Model}
			turns[ev.TurnID] = turn
		}
		turn.EventIDs = append(turn.EventIDs, ev.ID)
		if ev.Status == RouterEventFailed || ev.Kind == RouterEventRunFailed {
			turn.Status = RouterEventFailed
		} else if ev.Kind == RouterEventTurnSettled && turn.Status == "" {
			turn.Status = RouterEventDone
		}
	}
	for turnID, parentTurnID := range parentTurns {
		if turn := turns[turnID]; turn != nil {
			turn.ParentTurnID = parentTurnID
		}
	}
	for key, step := range steps {
		// 冲突只丢这一组 Step；Turn/Segment 与其余 Step 照常投影。
		if _, conflicted := stepConflicts[key]; conflicted {
			continue
		}
		if step.Seq < 0 {
			step.Seq = 0
		}
		projection.Steps = append(projection.Steps, *step)
	}
	sort.Slice(projection.Steps, func(i, j int) bool {
		a, b := projection.Steps[i], projection.Steps[j]
		aOrdered, bOrdered := a.Seq > 0, b.Seq > 0
		if aOrdered != bOrdered {
			return aOrdered
		}
		if aOrdered && a.Seq != b.Seq {
			return a.Seq < b.Seq
		}
		if stepOrder[a.TurnID+"\x00"+a.StepID] != stepOrder[b.TurnID+"\x00"+b.StepID] {
			return stepOrder[a.TurnID+"\x00"+a.StepID] < stepOrder[b.TurnID+"\x00"+b.StepID]
		}
		if a.TurnID != b.TurnID {
			return a.TurnID < b.TurnID
		}
		return a.StepID < b.StepID
	})
	for _, segment := range segments {
		for _, turn := range turns {
			if turn.ExecutionSegment == segment.ID {
				segment.TurnIDs = append(segment.TurnIDs, turn.ID)
			}
		}
		sort.Strings(segment.TurnIDs)
		projection.Segments = append(projection.Segments, *segment)
	}
	for _, turn := range turns {
		projection.Turns = append(projection.Turns, *turn)
	}
	sort.Slice(projection.Segments, func(i, j int) bool { return projection.Segments[i].ID < projection.Segments[j].ID })
	sort.Slice(projection.Turns, func(i, j int) bool { return projection.Turns[i].ID < projection.Turns[j].ID })
	if projection.Status == "" {
		projection.Status = "running"
	}
	return projection, nil
}
