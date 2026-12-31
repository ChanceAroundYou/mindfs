package mindfs

// Existing approval snapshots key a timed grant by its positive expiry.
// Owner identities use a disjoint namespace and change on every rebind.
func (p *ProjectDialogActionPilot) revision() int64 {
	if p.ownerRevision > 0 {
		return -p.ownerRevision
	}
	if p.ExpiresAt.IsZero() || p.ExpiresAt.UnixNano() <= 0 {
		return 0
	}
	return p.ExpiresAt.UnixNano()
}
func (p *ProjectDialogActionPilot) expiryNS() int64 {
	if p.ownerRevision > 0 {
		return 0
	}
	return p.ExpiresAt.UnixNano()
}
