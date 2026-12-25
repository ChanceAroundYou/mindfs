package agentgw

import "sync"

// SessionChannels tracks live SDK executions, never a client-provided session
// key. The process may be started lazily by the first SDK turn.
type SessionChannels struct {
	address string
	mu      sync.RWMutex
	active  map[string]*execution
}

type execution struct {
	id      CallerIdentity
	process func() int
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

// Bind supports ordinary dedicated SDK chats only. Workers must still pass
// the separate delegation and isolation gates before admission.
func (c *SessionChannels) Bind(id CallerIdentity, process func() int) func() {
	if c.Address() == "" || id.Role != RoleChat || id.UserID == "" || id.SessionKey == "" || id.RootID == "" || id.TaskID != "" || id.RunflowID != "" || id.RunflowNodeID != "" || process == nil {
		return func() {}
	}
	e := &execution{id, process}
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
	defer c.mu.RUnlock()
	var match *execution
	for _, e := range c.active {
		if e.process() == pid {
			if match != nil {
				return CallerIdentity{}, false
			}
			match = e
		}
	}
	if match == nil {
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
