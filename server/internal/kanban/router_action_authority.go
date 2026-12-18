package kanban

// RouterActionAuthority describes who can originate an action and whether the
// action needs the originating user's message body. Supervision events are a
// valid Router authority for current-task management; they are not a user
// message and therefore cannot authorize message-backed delivery.
type RouterActionAuthority struct {
	AllowsWithoutUserMessage bool
}

// routerActionAuthorities is the fail-closed action authority table. A new
// RouterActionKind must be classified here before it can be applied from an
// autonomous supervision turn.
var routerActionAuthorities = map[RouterActionKind]RouterActionAuthority{
	RouterActionSay:                 {AllowsWithoutUserMessage: true},
	RouterActionAskUser:             {AllowsWithoutUserMessage: true},
	RouterActionSilent:              {AllowsWithoutUserMessage: true},
	RouterActionNotifyUser:          {AllowsWithoutUserMessage: true},
	RouterActionEscalate:            {AllowsWithoutUserMessage: true},
	RouterActionCreateApproval:      {AllowsWithoutUserMessage: true},
	RouterActionSendToNode:          {AllowsWithoutUserMessage: true},
	RouterActionInterruptNode:       {AllowsWithoutUserMessage: true},
	RouterActionFinishWorktree:      {AllowsWithoutUserMessage: true},
	RouterActionSessionMaintenance:  {AllowsWithoutUserMessage: true},
	RouterActionRepointSession:      {AllowsWithoutUserMessage: true},
	RouterActionWithdrawComment:     {AllowsWithoutUserMessage: true},
	RouterActionReconcileNodeState:  {AllowsWithoutUserMessage: true},
	RouterActionRestoreNode:         {AllowsWithoutUserMessage: true},
	RouterActionSetNodeStatus:       {AllowsWithoutUserMessage: true},
	RouterActionSetNodeModel:        {AllowsWithoutUserMessage: true},
	RouterActionSetNodeSession:      {AllowsWithoutUserMessage: true},
	RouterActionSkipNode:            {AllowsWithoutUserMessage: true},
	RouterActionPatchRun:            {AllowsWithoutUserMessage: true},
	RouterActionSaveWorkflow:        {AllowsWithoutUserMessage: true},
	RouterActionRequestWorkflowSave: {AllowsWithoutUserMessage: true},
	RouterActionRetryNode:           {AllowsWithoutUserMessage: true},
	RouterActionResumeRun:           {AllowsWithoutUserMessage: true},
	RouterActionPauseTask:           {AllowsWithoutUserMessage: true},
	RouterActionPauseRun:            {AllowsWithoutUserMessage: true},
	RouterActionResumeTask:          {AllowsWithoutUserMessage: true},
	RouterActionCancelNode:          {AllowsWithoutUserMessage: true},
	RouterActionCancelRun:           {AllowsWithoutUserMessage: true},
	RouterActionCancelTask:          {AllowsWithoutUserMessage: true},
	RouterActionRecordAcceptance:    {AllowsWithoutUserMessage: true},
	RouterActionRenameTask:          {AllowsWithoutUserMessage: true},
	RouterActionComplete:            {AllowsWithoutUserMessage: true},
	RouterActionMessageAgent:        {AllowsWithoutUserMessage: true},
	RouterActionRunWorkflow:         {AllowsWithoutUserMessage: true},
	RouterActionDeliver:             {AllowsWithoutUserMessage: false},
	RouterActionAnswerWaiting:       {AllowsWithoutUserMessage: false},
}

// RouterActionAllowedWithoutUserMessage reports whether a supervision event
// may execute this action without inventing a user activity. Message-free
// actions still pass their normal validation, role, and approval checks.
func RouterActionAllowedWithoutUserMessage(kind RouterActionKind) bool {
	authority, ok := routerActionAuthorities[kind]
	return ok && authority.AllowsWithoutUserMessage
}

// RouterActionRequiresUserMessage reports whether the action needs an actual
// user message represented by a TaskActivity. Event payload text never
// substitutes for one.
func RouterActionRequiresUserMessage(kind RouterActionKind) bool {
	authority, ok := routerActionAuthorities[kind]
	return !ok || !authority.AllowsWithoutUserMessage
}
