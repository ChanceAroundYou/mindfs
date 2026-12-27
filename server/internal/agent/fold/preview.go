package fold

// The rehearsal path.
//
// Shadow mode has to answer one question on a live node: what would mode=on do
// with this request, and how much would it save? Answering it must not render a
// pointer, write an archive, or touch the body — a rehearsal that leaves side
// effects behind is not a rehearsal, and an archive written by shadow would make
// a later mode=on turn reuse a block it never folded.
//
// It does commit the keys it would fold, though. Without that every request
// would look unfolded, the rail would fire on every turn, and the rehearsal
// would describe a policy nobody is going to run (I8).
//
// The arithmetic mirrors Engine.Fold's real path, including the net-savings
// probe and batch state. Pointer-card token cost comes from the same probeNet
// encoder; chunk byte accounting still uses the scanned span widths, so the
// min/max fold-budget edges can differ by JSON escaping overhead. The decision
// itself depends on estimated tokens, net savings and eligibility.

// preview applies the policy and reports what a fold would have done.
func (e *Engine) preview(req Request, conv *Conversation, candidates []Candidate, estimate Estimate, cold bool, coldReason string, out Outcome) Outcome {
	batch := req.Session.Batch
	var profile *rebuildProfile
	if len(conv.Blocks) > 0 {
		profile = &rebuildProfile{body: req.Body, blocks: conv.Blocks}
	}
	// Rehearsals forward unmodified bytes. Observed history is comparable
	// only until a simulated pointer would make the two paths diverge.
	canMatch := out.FirstForward == nil || out.FirstForward.Blocks == 0
	if len(candidates) == 0 {
		if canMatch {
			out.Prefix = profile.bindPrefixes(req.Body, conv.HistoryEnd, nil, nil, req.Session)
		}
		batch.ReplacePending(nil)
		current := out.Estimated
		if estimate.Actual > 0 {
			current = estimate.Actual
		}
		window := e.effectiveWindow(req, out.Model)
		policyIn := PolicyInput{
			Estimate:            estimate,
			Current:             current,
			Cold:                cold,
			ColdReason:          coldReason,
			Window:              window,
			RequestsSinceCommit: batch.RequestsSinceCommit,
			HasCommitted:        batch.HasCommitted,
			TriggerLatched:      batch.TriggerLatched,
			ColdTriggerLatched:  batch.ColdTriggerLatched,
			PressureLatched:     batch.PressureLatched,
			PreviousFallback:    batch.FallbackTarget,
		}
		_, decided := DecidePolicy(e.cfg, policyIn)
		observePolicyShadows(&out, req, e.cfg, policyIn, nil, nil, nil, nil)
		batch.NotePolicyHysteresis(decided)
		if decided.Decision == GateFold {
			decided.Decision = GateNoBacklog
		}
		decided.Candidates = 0
		out.Projected = decided.Projected
		applyPreviewDecision(&out, decided)
		phase1SelectionDiagnostics(&out, e.cfg, req.Session, decided.PolicyReason)
		out.Verdict = Verdict{Block: true, Reason: decided.Decision}
		return out
	}

	scaleNum, scaleDen := estimate.Scale()
	used := make([]bool, len(candidates))
	stickyTokens := 0
	for index, candidate := range candidates {
		if !candidate.Committed {
			continue
		}
		used[index] = true
		out.StickyBlocks++
		out.FoldedBlocks++
		out.FoldedTokens += candidate.Result.Tokens
		net, ok := e.probeNet(req.Body, candidate)
		if ok {
			out.StickyNetTokens += net
		}
		if profile != nil {
			profile.noteSticky(candidate, net, ok)
		}
		stickyTokens += candidate.Result.Tokens
	}

	if canMatch && out.StickyBlocks == 0 {
		out.Prefix = profile.bindPrefixes(req.Body, conv.HistoryEnd, nil, nil, req.Session)
	}
	active := make(map[PointerCacheKey]int, len(candidates))
	probes := make([]candidateProbe, len(candidates))
	for index, candidate := range candidates {
		if used[index] || candidate.Committed {
			continue
		}
		if len(candidate.Result.Parts) > 0 {
			part := candidate.Result.Parts[0]
			probes[index].width = part.End - part.Start
		}
		if net, ok := e.probeNet(req.Body, candidate); ok {
			active[candidate.Key] = net
			probes[index].ok = true
			probes[index].net = net
		}
	}
	pendingNet, pendingCount := batch.ReplacePending(active)

	// Shadow forwards the unfolded body, so the upstream-reported context still
	// contains the blocks mode=on would have folded away. Subtract them, scaled
	// to upstream tokens, or the rehearsal would fire earlier than the real
	// planner and over-report fold events.
	current := out.Estimated - stickyTokens
	if estimate.Actual > 0 {
		current = estimate.Actual - stickyTokens*scaleNum/scaleDen
	}
	largeBlock := false
	for index, candidate := range candidates {
		if !used[index] && candidate.Result.Tokens >= e.cfg.LargeBlockTokens {
			largeBlock = true
			break
		}
	}
	window := e.effectiveWindow(req, out.Model)
	policyIn := PolicyInput{
		Estimate:            estimate,
		Current:             current,
		Cold:                cold,
		ColdReason:          coldReason,
		LargeBlock:          largeBlock,
		Window:              window,
		PendingNet:          pendingNet,
		PendingCandidates:   pendingCount,
		RequestsSinceCommit: batch.RequestsSinceCommit,
		HasCommitted:        batch.HasCommitted,
		TriggerLatched:      batch.TriggerLatched,
		ColdTriggerLatched:  batch.ColdTriggerLatched,
		PressureLatched:     batch.PressureLatched,
		PreviousFallback:    batch.FallbackTarget,
	}
	budget, decided := DecidePolicy(e.cfg, policyIn)
	observePolicyShadows(&out, req, e.cfg, policyIn, candidates, used, probes, profile)
	batch.NotePolicyHysteresis(decided)
	decided.Candidates = len(candidates)
	out.Projected = decided.Projected
	applyPreviewDecision(&out, decided)

	if !budget.CommitNew {
		phase1SelectionDiagnostics(&out, e.cfg, req.Session, decided.PolicyReason)
	}
	if budget.CommitNew {
		newBytes, newTokens, newNet, newBlocks := 0, 0, 0, 0
		committed := make([]PointerCacheKey, 0, len(candidates))
		earliest := -1
		selection := selectCandidates(e.cfg, req.Session, decided.PolicyReason, len(req.Body), candidates, used, probes, budget, profile)
		applySelection(&out, selection)
		if selection.Rejected {
			decided.Decision = GateBatchPending
			decided.PolicyReason = PolicyBatchPending
			decided.DelayReason = selection.DelayReason
			if decided.DelayReason == "" {
				decided.DelayReason = DelayRebuildCost
			}
			out.PolicyReason = decided.PolicyReason
			out.DelayReason = decided.DelayReason
		} else {
			newBytes = selection.Bytes
			newTokens = selection.Tokens
			newNet = selection.NetTokens
			newBlocks = len(selection.Picked)
			earliest = selection.Earliest
			for _, index := range selection.Picked {
				committed = append(committed, candidates[index].Key)
			}
			if budget.MinNewBytes > 0 && newBytes < budget.MinNewBytes {
				decided.Decision = GateNoBacklog
			} else {
				for _, key := range committed {
					// Add, not CommitAll: a rehearsal must not persist a commitment,
					// or a later mode=on turn would skip the blocks it never folded.
					req.Session.Commits.Add(key)
				}
				batch.NoteNewCommit(committed)
				out.FoldedTokens += newTokens
				out.FoldedBlocks += newBlocks
				out.NewBlocks = newBlocks
				out.NewNetTokens = newNet
				out.EarliestModified = earliest
				out.NewEarliestModified = earliest
			}
		}
	}

	decided.WouldFoldTokens = out.FoldedTokens
	decided.WouldFoldBlocks = out.FoldedBlocks
	out.Verdict = Verdict{Block: true, Reason: decided.Decision}
	return out
}

func applyPreviewDecision(out *Outcome, decided Decision) {
	out.PolicyReason = decided.PolicyReason
	out.DelayReason = decided.DelayReason
	out.PendingNetTokens = decided.PendingNetTokens
	out.PendingCandidates = decided.PendingCandidates
	out.RequestsSinceCommit = decided.RequestsSinceCommit
	out.BatchInterval = decided.BatchInterval
	out.NetSavingsThreshold = decided.NetSavingsThreshold
	out.FallbackTarget = decided.FallbackTarget
	out.TriggerLatched = decided.TriggerLatched
	out.ColdTriggerLatched = decided.ColdTriggerLatched
	out.Window = decided.Window
	out.WindowEmergencyToken = decided.WindowEmergencyToken
}
