package usecase

import agenttypes "mindfs/server/internal/agent/types"

func applyTurnCorrection(state *turnStreamState, thought *thoughtAnchor, provisional *provisionalStreamWriter, event *agenttypes.Event) bool {
	correction, ok := event.Data.(agenttypes.MessageCorrection)
	if !ok {
		return false
	}
	content, remap, ok := state.correct(correction)
	if !ok {
		return false
	}
	remapThought(thought, content, remap)
	provisional.correct(content, remap)
	correction.TurnContent = content
	event.Data = correction
	return true
}

func (s *turnStreamState) correct(c agenttypes.MessageCorrection) (string, func(int) int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	remap, ok := s.text.Correct(c)
	if !ok {
		return "", nil, false
	}
	s.content = s.text.String()
	for i := range s.aux {
		a := &s.aux[i]
		if a.OffsetSet {
			a.Offset = remap(a.Offset)
			a.Line = currentAssistantLine(s.content[:a.Offset])
		}
	}
	for id, card := range s.toolCards {
		card.offset = remap(card.offset)
		card.line = currentAssistantLine(s.content[:card.offset])
		s.toolCards[id] = card
	}
	return s.content, remap, true
}

func remapThought(a *thoughtAnchor, content string, remap func(int) int) {
	if a.anchored {
		a.offset = remap(a.offset)
		a.line = currentAssistantLine(content[:a.offset])
	}
}
