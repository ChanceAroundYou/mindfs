package proxy

type providerRecovery struct {
	gateway                string
	attempts, replacements int
}

func (r providerRecovery) outcome() string {
	if r.replacements > 1 {
		return "replaced_twice"
	}
	if r.replacements == 1 && r.attempts == 2 {
		return "replaced_retry_failed"
	}
	if r.replacements == 1 {
		return "replaced"
	}
	if r.attempts > 0 {
		return "retry_failed"
	}
	return ""
}
