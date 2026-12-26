package fold

// SelectionRejections counts evaluated net-benefit combinations by their
// first failing test. One request can contain both rejected combinations and a
// winner. No counts are synthesized for requests that never ran that search.
type SelectionRejections struct {
	BelowMinBytes              int `json:"below_min_bytes,omitempty"`
	BelowMinNet                int `json:"below_min_net,omitempty"`
	RebuildNonTextUnknown      int `json:"rebuild_nontext_unknown,omitempty"`
	RebuildDistributionUnknown int `json:"rebuild_distribution_unknown,omitempty"`
	RebuildOtherUnknown        int `json:"rebuild_other_unknown,omitempty"`
	NonPositiveBenefit         int `json:"non_positive_benefit,omitempty"`
}

func (r SelectionRejections) Total() int {
	return r.BelowMinBytes + r.BelowMinNet + r.RebuildNonTextUnknown +
		r.RebuildDistributionUnknown + r.RebuildOtherUnknown + r.NonPositiveBenefit
}

func (r *SelectionRejections) noteUnknown(source string) {
	switch source {
	case RebuildSourceNonTextUnknown:
		r.RebuildNonTextUnknown++
	case RebuildSourceDistributionUnknown:
		r.RebuildDistributionUnknown++
	default:
		r.RebuildOtherUnknown++
	}
}
