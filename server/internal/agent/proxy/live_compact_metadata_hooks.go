package proxy

func (r foldResult) firstForwardBlocks() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.NewBlocks
}

func (r foldResult) firstForwardReused() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.ReusedBlocks
}
