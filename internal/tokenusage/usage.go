// Package tokenusage records provider-reported token usage by role.
//
// Counts use pointers so an unreported counter stays absent (unknown) and is
// never confused with an explicitly reported zero. InputTokens is the total
// input reported by the producer, including cached input when the producer
// folds caching into its input count; cache counters are the reported cached
// components of that input.
package tokenusage

const (
	// RoleEvaluatedAgent identifies the agent under evaluation.
	RoleEvaluatedAgent = "evaluated_agent"
	// RoleJudge identifies one judge, including independent members of a
	// multi-judge plan.
	RoleJudge = "judge"
	// RoleUserSimulator identifies the simulated user model in multi-turn cases.
	RoleUserSimulator = "user_simulator"
)

// Counts holds reported token counters. A nil field means the producer did not
// report that counter; a non-nil zero is an explicit zero. Partial marks an
// additive aggregate where at least one contributing attempt did not report a
// counter; known counters then contain only the reported portion. Aggregate
// marks counters merged from multiple contributions: their total is derived at
// each contribution boundary, so a missing TotalTokens on an Aggregate row
// stays unknown and is never re-derived from the merged input/output. Older
// JSON without aggregate decodes as a non-aggregate contribution.
type Counts struct {
	InputTokens      *int `json:"input_tokens,omitempty"`
	OutputTokens     *int `json:"output_tokens,omitempty"`
	CacheReadTokens  *int `json:"cache_read_input_tokens,omitempty"`
	CacheWriteTokens *int `json:"cache_write_input_tokens,omitempty"`
	TotalTokens      *int `json:"total_tokens,omitempty"`
	Partial          bool `json:"partial,omitempty"`
	Aggregate        bool `json:"aggregate,omitempty"`
}

// Entry attributes one role's usage to the configuration and model it ran under.
type Entry struct {
	Counts

	Role          string `json:"role"`
	Configuration string `json:"configuration,omitempty"`
	JudgeID       string `json:"judge_id,omitempty"`
	JudgeType     string `json:"judge_type,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
}

// ModelUsage pairs reported usage with the model that reported it.
type ModelUsage struct {
	Counts

	Model string `json:"model,omitempty"`
}

// Report groups per-role usage. It is used both per case and aggregated for a run.
type Report struct {
	EvaluatedAgent []Entry `json:"evaluated_agent,omitempty"`
	Judges         []Entry `json:"judges,omitempty"`
	UserSimulator  []Entry `json:"user_simulator,omitempty"`
}

// Ptr returns a pointer to v, for building an explicitly reported counter.
func Ptr(v int) *int {
	return new(v)
}

// Known reports whether any counter was reported.
func (c Counts) Known() bool {
	return c.InputTokens != nil || c.OutputTokens != nil || c.CacheReadTokens != nil ||
		c.CacheWriteTokens != nil || c.TotalTokens != nil
}

// Clone returns a copy of the counts.
func (c Counts) Clone() *Counts {
	clone := c
	return &clone
}

// InputTotal returns the reported total input tokens, or zero when unavailable.
func (c Counts) InputTotal() int {
	if c.InputTokens == nil {
		return 0
	}
	return *c.InputTokens
}

// OutputTotal returns the reported output tokens, or zero when unavailable.
func (c Counts) OutputTotal() int {
	if c.OutputTokens == nil {
		return 0
	}
	return *c.OutputTokens
}

// EffectiveTotal returns the reported total, or Input + Output when both are
// known on a single contribution. It returns nil when neither form can be
// determined, including for an aggregate whose merged counters did not come
// with a total.
func (c Counts) EffectiveTotal() *int {
	if c.TotalTokens != nil {
		return c.TotalTokens
	}
	if c.Aggregate {
		return nil
	}
	if c.InputTokens != nil && c.OutputTokens != nil {
		return Ptr(*c.InputTokens + *c.OutputTokens)
	}
	return nil
}

// Sum adds the reported counters from a and b. A counter neither side reported
// remains nil; if only one side reported a counter, the known value is kept
// and Partial is set so callers do not mistake a partial sum for a complete
// one. Total derivation happens at each individual contribution, so the sum is
// independent of grouping order.
func Sum(a, b *Counts) *Counts {
	if a == nil {
		if b == nil {
			return nil
		}
		return b.Clone()
	}
	if b == nil {
		return a.Clone()
	}
	sum := &Counts{
		Partial:   a.Partial || b.Partial,
		Aggregate: true,
	}
	sum.InputTokens = sumPtr(a.InputTokens, b.InputTokens, &sum.Partial)
	sum.OutputTokens = sumPtr(a.OutputTokens, b.OutputTokens, &sum.Partial)
	sum.CacheReadTokens = sumPtr(a.CacheReadTokens, b.CacheReadTokens, &sum.Partial)
	sum.CacheWriteTokens = sumPtr(a.CacheWriteTokens, b.CacheWriteTokens, &sum.Partial)
	sum.TotalTokens = sumPtr(a.EffectiveTotal(), b.EffectiveTotal(), &sum.Partial)
	if !sum.Known() {
		return nil
	}
	return sum
}

// Max takes the higher reported value for each counter. It is used for
// cumulative snapshots such as session files that repeat rolling meters.
func Max(a, b *Counts) *Counts {
	if a == nil {
		if b == nil {
			return nil
		}
		return b.Clone()
	}
	if b == nil {
		return a.Clone()
	}
	maxed := &Counts{
		Partial:          a.Partial || b.Partial,
		Aggregate:        a.Aggregate || b.Aggregate,
		InputTokens:      maxPtr(a.InputTokens, b.InputTokens),
		OutputTokens:     maxPtr(a.OutputTokens, b.OutputTokens),
		CacheReadTokens:  maxPtr(a.CacheReadTokens, b.CacheReadTokens),
		CacheWriteTokens: maxPtr(a.CacheWriteTokens, b.CacheWriteTokens),
		TotalTokens:      maxPtr(a.TotalTokens, b.TotalTokens),
	}
	if !maxed.Known() {
		return nil
	}
	return maxed
}

func sumPtr(a, b *int, partial *bool) *int {
	switch {
	case a == nil && b == nil:
		return nil
	case a == nil:
		*partial = true
		return Ptr(*b)
	case b == nil:
		*partial = true
		return Ptr(*a)
	default:
		return Ptr(*a + *b)
	}
}

func maxPtr(a, b *int) *int {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case *a >= *b:
		return a
	default:
		return b
	}
}

// MergeEntry combines two entries for the same slot, summing reported counters.
func MergeEntry(a, b Entry) Entry {
	merged := a
	if counts := Sum(&a.Counts, &b.Counts); counts != nil {
		merged.Counts = *counts
	}
	return merged
}

// MergeReports combines two reports. Entries for the same role, configuration,
// judge, provider, and model are summed; different identities stay separate.
// Missing provider or model identity stays in its own bucket rather than
// merging into a known identity.
func MergeReports(a, b *Report) *Report {
	if a == nil && b == nil {
		return nil
	}
	if a == nil {
		return b.Clone()
	}
	if b == nil {
		return a.Clone()
	}
	return &Report{
		EvaluatedAgent: mergeEntries(a.EvaluatedAgent, b.EvaluatedAgent),
		Judges:         mergeEntries(a.Judges, b.Judges),
		UserSimulator:  mergeEntries(a.UserSimulator, b.UserSimulator),
	}
}

// Clone returns a deep copy of the report.
func (r *Report) Clone() *Report {
	if r == nil {
		return nil
	}
	return &Report{
		EvaluatedAgent: append([]Entry(nil), r.EvaluatedAgent...),
		Judges:         append([]Entry(nil), r.Judges...),
		UserSimulator:  append([]Entry(nil), r.UserSimulator...),
	}
}

// Empty reports whether the report has no entries.
func (r *Report) Empty() bool {
	return r == nil || (len(r.EvaluatedAgent) == 0 && len(r.Judges) == 0 && len(r.UserSimulator) == 0)
}

func mergeEntries(existing, added []Entry) []Entry {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	merged := append([]Entry(nil), existing...)
	for _, entry := range added {
		matched := false
		for i := range merged {
			if sameSlot(merged[i], entry) {
				merged[i] = MergeEntry(merged[i], entry)
				matched = true
				break
			}
		}
		if !matched {
			merged = append(merged, entry)
		}
	}
	return merged
}

func sameSlot(a, b Entry) bool {
	if a.Role != b.Role || a.Configuration != b.Configuration ||
		a.JudgeID != b.JudgeID || a.JudgeType != b.JudgeType {
		return false
	}
	return a.Provider == b.Provider && a.Model == b.Model
}
