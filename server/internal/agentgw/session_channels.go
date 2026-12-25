package agentgw

import "sync"

// SessionChannels tracks live SDK executions, never a client-provided session
// key. The process may be started lazily by the first SDK turn.
type SessionChannels struct {
	Receipts  *Receipts
	LocalUser CallerIdentity // initialized once before serving, never an operator
	address   string
	mu        sync.RWMutex
	active    map[string]*execution
}

type execution struct {
	id      CallerIdentity
	process func() int
	active  func() bool
}

func NewSessionChannels(address string) *SessionChannels {
	return &SessionChannels{address: address, active: make(map[string]*execution)}
}

func (c *SessionChannels) Address() string {
	if c == nil {
		return ""
	}
	return c.address
}

// Bind accepts ordinary chats only. Worker bindings require a live run check.
func (c *SessionChannels) Bind(id CallerIdentity, process func() int) func() {
	if c.Address() == "" || id.Role != RoleChat || id.UserID == "" || id.SessionKey == "" || id.RootID == "" || id.TaskID != "" || id.RunflowID != "" || id.RunflowNodeID != "" || process == nil {
		return func() {}
	}
	return c.bind(&execution{id: id, process: process})
}

func (c *SessionChannels) BindWorker(id CallerIdentity, process func() int, active func() bool) func() {
	if c.Address() == "" || id.Role != RoleWorker || id.UserID == "" || id.RootID == "" || id.SessionKey == "" || id.TaskID == "" || id.RunflowID == "" || id.RunflowNodeID == "" || active == nil || process == nil {
		return func() {}
	}
	return c.bind(&execution{id: id, process: process, active: active})
}

func (c *SessionChannels) bind(e *execution) func() {
	id := e.id
	c.mu.Lock()
	c.active[id.SessionKey] = e
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.active[id.SessionKey] == e {
			delete(c.active, id.SessionKey)
		}
	}
}

func (c *SessionChannels) Resolve(pid int) (CallerIdentity, bool) {
	if c == nil || pid <= 0 {
		return CallerIdentity{}, false
	}
	c.mu.RLock()
	var match *execution
	for _, e := range c.active {
		if e.process() == pid {
			if match != nil {
				c.mu.RUnlock()
				return CallerIdentity{}, false
			}
			match = e
		}
	}
	c.mu.RUnlock()
	if match == nil || match.active != nil && !match.active() {
		return CallerIdentity{}, false
	}
	// The store check ran outside the registry lock. Recheck ownership.
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.active[match.id.SessionKey] != match || match.process() != pid {
		return CallerIdentity{}, false
	}
	return match.id, true
}

func (c *SessionChannels) revoke(sessionKey string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.active, sessionKey)
}
