// Package skillactivation extracts normalized Skill activation evidence from
// engine-native transcript observations.
//
// Activation records are informational and decoupled from task grading. Only a
// complete observation from a supported adapter permits treating zero matching
// records as confirmed absence; missing, empty, unparseable, truncated, failed,
// or unsupported observations stay unknown or unsupported so they cannot
// silently satisfy a negative routing check.
package skillactivation

import (
	"strings"

	"github.com/alibaba/skill-up/pkg/transcript"
)

// Mode declares whether an engine exposes native Skill activation events.
type Mode string

const (
	// ModeUnsupported means the engine exposes no native Skill activation event.
	ModeUnsupported Mode = ""
	// ModeNativeToolCall means the engine emits a structured Skill tool call and result.
	ModeNativeToolCall Mode = "native_tool_call"
)

// IdentityKind identifies which Skill name an engine writes into its native tool call.
type IdentityKind string

const (
	// IdentityInstallDir means the engine reports the installed directory basename.
	IdentityInstallDir IdentityKind = "install_dir"
	// IdentityDeclaredName means the engine reports the SKILL.md frontmatter name.
	IdentityDeclaredName IdentityKind = "declared_name"
)

// Capability declares how an engine adapter exposes native Skill activation evidence.
// The zero value means native Skill activation is unsupported.
type Capability struct {
	Mode         Mode
	IdentityKind IdentityKind
	ToolName     string
	ArgKey       string
}

// Supported reports whether this capability exposes native Skill activation evidence.
func (c Capability) Supported() bool {
	return c.Mode == ModeNativeToolCall &&
		(c.IdentityKind == IdentityInstallDir || c.IdentityKind == IdentityDeclaredName) &&
		c.ToolName != "" && c.ArgKey != ""
}

// Status describes the completeness of the activation observation for a run.
// Only StatusComplete permits treating zero matching records as confirmed absence.
type Status string

const (
	// StatusComplete means a structured native transcript was decoded without
	// parse errors, stream errors, or execution failures.
	StatusComplete Status = "complete"
	// StatusIncomplete means the trace was truncated, had parse or stream errors,
	// or belonged to a failed run. Pre-failure records are kept, and unobserved
	// Skills remain unknown.
	StatusIncomplete Status = "incomplete"
	// StatusEmpty means a structured transcript artifact existed but held no
	// valid JSON object records (for example, blank or null-only lines).
	StatusEmpty Status = "empty"
	// StatusMissing means no structured native transcript was available,
	// including when an adapter fell back to plain-text stdout.
	StatusMissing Status = "missing"
	// StatusUnsupported means the engine adapter does not declare native Skill
	// activation support.
	StatusUnsupported Status = "unsupported"
)

// Reason gives a closed, low-cardinality cause whenever Status != StatusComplete.
type Reason string

const (
	// ReasonNone is used when Status is StatusComplete.
	ReasonNone Reason = ""
	// ReasonEngineUnsupported means the adapter exposes no native Skill activation signal.
	ReasonEngineUnsupported Reason = "engine_unsupported"
	// ReasonNoTranscript means neither a structured trace nor fallback transcript exists.
	ReasonNoTranscript Reason = "no_transcript"
	// ReasonNoStructuredEvents means only a plain-text fallback or partial turn
	// without structured events was available.
	ReasonNoStructuredEvents Reason = "no_structured_transcript"
	// ReasonNoValidRecords means the transcript contained zero valid JSON objects.
	ReasonNoValidRecords Reason = "no_valid_records"
	// ReasonUnparseableTranscript means the transcript had decode errors and zero valid objects.
	ReasonUnparseableTranscript Reason = "unparseable_transcript"
	// ReasonParseError means at least one line failed to decode or read truncated.
	ReasonParseError Reason = "parse_error"
	// ReasonStreamError means the transcript reported a run-level error event.
	ReasonStreamError Reason = "stream_error"
	// ReasonExecutionError means the agent execution failed or timed out.
	ReasonExecutionError Reason = "execution_error"
)

// EventKind classifies one observed native Skill tool call.
type EventKind string

const (
	// KindInvoked means a native Skill tool call was observed without a paired
	// terminal tool result (for example, due to truncation or missing call_id).
	KindInvoked EventKind = "invoked"
	// KindLoaded means the Skill tool call paired with a successful tool result.
	KindLoaded EventKind = "loaded"
	// KindLoadFailed means the Skill tool call paired with an error tool result.
	KindLoadFailed EventKind = "load_failed"
)

// Outcome classifies whether a specific Skill was activated in a Report.
type Outcome string

const (
	// OutcomeLoaded means the Skill was loaded successfully at least once.
	OutcomeLoaded Outcome = "loaded"
	// OutcomeInvoked means the Skill was invoked without a confirmed terminal result.
	OutcomeInvoked Outcome = "invoked"
	// OutcomeLoadFailed means the Skill was invoked and its load returned an error.
	OutcomeLoadFailed Outcome = "load_failed"
	// OutcomeAbsent means the observation was complete and the Skill was never invoked.
	OutcomeAbsent Outcome = "absent"
	// OutcomeUnknown means the Skill was not observed and the trace cannot establish absence.
	OutcomeUnknown Outcome = "unknown"
	// OutcomeUnsupported means the engine does not expose native activation evidence.
	OutcomeUnsupported Outcome = "unsupported"
)

// RunOutcome records whether the agent execution finished without an execution error.
type RunOutcome uint8

const (
	// RunSucceeded means the agent run completed normally.
	RunSucceeded RunOutcome = iota
	// RunFailed means the agent run errored, timed out, or exited abnormally.
	RunFailed
)

const (
	toolResultSuccess = "success"
	toolResultError   = "error"
)

// TranscriptIntegrity records parse-completeness signals captured while an
// adapter decoded a native structured transcript.
type TranscriptIntegrity struct {
	Structured   bool
	ValidRecords int
	ParseErrors  int
	StreamError  bool
	Incomplete   bool
}

// AggregateIntegrity folds per-turn integrity observations from a multi-turn
// run into a single case-level observation. It returns nil when no turn
// produced a structured transcript; if some turns were structured and another
// lacked a structured transcript or valid records, the aggregate stays
// structured (so positive records from healthy turns are preserved) while
// marking Incomplete so unobserved Skills stay unknown.
func AggregateIntegrity(turns []*TranscriptIntegrity) *TranscriptIntegrity {
	if len(turns) == 0 {
		return nil
	}
	var merged TranscriptIntegrity
	anyStructured := false
	missingTurn := false
	for _, turn := range turns {
		if turn == nil || !turn.Structured {
			missingTurn = true
			continue
		}
		anyStructured = true
		merged.ValidRecords += turn.ValidRecords
		merged.ParseErrors += turn.ParseErrors
		merged.StreamError = merged.StreamError || turn.StreamError
		merged.Incomplete = merged.Incomplete || turn.Incomplete || turn.ValidRecords == 0
	}
	if !anyStructured {
		return nil
	}
	merged.Structured = true
	if missingTurn {
		merged.Incomplete = true
	}
	return &merged
}

// InstalledSkill maps a run's installed directory basename to its SKILL.md
// frontmatter name. It is passed into Extract for identity resolution and is
// not repeated inside every case report.
type InstalledSkill struct {
	DeclaredName   string
	InstallDirName string
}

func (s InstalledSkill) canonicalName() string {
	if s.DeclaredName != "" {
		return s.DeclaredName
	}
	return s.InstallDirName
}

// Observation carries the adapter capability, installed Skill catalog, parsed
// transcript, and parse-completeness metadata for one run.
type Observation struct {
	Capability Capability
	Catalog    []InstalledSkill
	Transcript transcript.Transcript
	Integrity  *TranscriptIntegrity
	RunOutcome RunOutcome
}

// Record is one normalized native Skill activation event. Array order in
// Report.Records preserves observation order.
type Record struct {
	Skill   string    `json:"skill,omitempty"`
	RawName string    `json:"raw_name"`
	Kind    EventKind `json:"kind"`
	Turn    int       `json:"turn,omitempty"`
	Tool    string    `json:"tool"`
	CallID  string    `json:"call_id,omitempty"`
}

// Report is the normalized Skill activation observation for one case execution.
// IdentityKind records which Skill name space the adapter emits in Record.RawName
// (install directory basename vs. SKILL.md frontmatter name) separately from the
// resolved canonical name in Record.Skill; it is empty when Status is StatusUnsupported.
type Report struct {
	Status       Status       `json:"status"`
	Reason       Reason       `json:"reason,omitempty"`
	IdentityKind IdentityKind `json:"identity_kind,omitempty"`
	Records      []Record     `json:"records"`
}

// Extract normalizes native Skill activation evidence from obs.
func Extract(obs Observation) *Report {
	if !obs.Capability.Supported() {
		return &Report{
			Status:  StatusUnsupported,
			Reason:  ReasonEngineUnsupported,
			Records: []Record{},
		}
	}
	status, reason := classifyStatus(obs)
	return &Report{
		Status:       status,
		Reason:       reason,
		IdentityKind: obs.Capability.IdentityKind,
		Records:      extractRecords(obs),
	}
}

// SkillOutcome derives the routing outcome for canonicalSkill from r.
// Positive observations recorded before a failure or truncation are preserved;
// only StatusComplete can yield OutcomeAbsent.
func (r *Report) SkillOutcome(canonicalSkill string) Outcome {
	if r == nil {
		return OutcomeUnknown
	}
	if r.Status == StatusUnsupported {
		return OutcomeUnsupported
	}
	if canonicalSkill != "" {
		if outcome, ok := bestObservedOutcome(r.Records, canonicalSkill); ok {
			return outcome
		}
	}
	if r.Status == StatusComplete {
		return OutcomeAbsent
	}
	return OutcomeUnknown
}

func classifyStatus(obs Observation) (Status, Reason) {
	if obs.Integrity == nil || !obs.Integrity.Structured {
		if len(obs.Transcript) > 0 {
			return StatusMissing, ReasonNoStructuredEvents
		}
		return StatusMissing, ReasonNoTranscript
	}
	if obs.Integrity.ValidRecords == 0 {
		if obs.Integrity.ParseErrors > 0 {
			return StatusIncomplete, ReasonUnparseableTranscript
		}
		return StatusEmpty, ReasonNoValidRecords
	}
	if obs.Integrity.ParseErrors > 0 {
		return StatusIncomplete, ReasonParseError
	}
	if obs.Integrity.StreamError {
		return StatusIncomplete, ReasonStreamError
	}
	if obs.Integrity.Incomplete {
		return StatusIncomplete, ReasonNoStructuredEvents
	}
	if obs.RunOutcome == RunFailed {
		return StatusIncomplete, ReasonExecutionError
	}
	return StatusComplete, ReasonNone
}

func extractRecords(obs Observation) []Record {
	if obs.Integrity == nil || !obs.Integrity.Structured || len(obs.Transcript) == 0 {
		return []Record{}
	}
	var records []Record
	for _, msg := range obs.Transcript {
		if msg.Role != transcript.RoleToolCall || msg.ToolCall == nil || msg.ToolCall.Name != obs.Capability.ToolName {
			continue
		}
		records = append(records, Record{
			RawName: rawStringArg(msg.ToolCall.Arguments, obs.Capability.ArgKey),
			Kind:    KindInvoked,
			Turn:    msg.Turn,
			Tool:    msg.ToolCall.Name,
			CallID:  msg.ToolCall.ID,
		})
	}
	if len(records) == 0 {
		return []Record{}
	}
	applyToolResults(records, obs.Transcript)
	for i := range records {
		records[i].Skill = resolveInstalledSkill(records[i].RawName, obs.Capability.IdentityKind, obs.Catalog)
	}
	return records
}

func applyToolResults(records []Record, tr transcript.Transcript) {
	wanted := make(map[string]struct{}, len(records))
	for _, rec := range records {
		if rec.CallID != "" {
			wanted[rec.CallID] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return
	}
	outcomes := make(map[string]EventKind, len(wanted))
	for _, msg := range tr {
		if msg.Role != transcript.RoleToolResult || msg.ToolResult == nil || msg.ToolResult.CallID == "" {
			continue
		}
		if _, ok := wanted[msg.ToolResult.CallID]; !ok {
			continue
		}
		if kind, ok := eventKindFromToolStatus(msg.ToolResult.Status); ok {
			outcomes[msg.ToolResult.CallID] = kind
		}
	}
	for i := range records {
		if records[i].CallID == "" {
			continue
		}
		if kind, ok := outcomes[records[i].CallID]; ok {
			records[i].Kind = kind
		}
	}
}

func eventKindFromToolStatus(status string) (EventKind, bool) {
	switch status {
	case toolResultSuccess:
		return KindLoaded, true
	case toolResultError:
		return KindLoadFailed, true
	default:
		return "", false
	}
}

func rawStringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	raw, ok := args[key].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return ""
	}
	return raw
}

func resolveInstalledSkill(rawName string, kind IdentityKind, catalog []InstalledSkill) string {
	if rawName == "" || len(catalog) == 0 {
		return ""
	}
	switch kind {
	case IdentityInstallDir:
		for _, skill := range catalog {
			if skill.InstallDirName == rawName {
				return skill.canonicalName()
			}
		}
	case IdentityDeclaredName:
		for _, skill := range catalog {
			if skill.DeclaredName != "" && skill.DeclaredName == rawName {
				return skill.canonicalName()
			}
		}
		for _, skill := range catalog {
			if skill.DeclaredName == "" && skill.InstallDirName == rawName {
				return skill.canonicalName()
			}
		}
	}
	return ""
}

func bestObservedOutcome(records []Record, canonicalSkill string) (Outcome, bool) {
	bestRank := 0
	var best Outcome
	for _, rec := range records {
		if rec.Skill != canonicalSkill {
			continue
		}
		outcome, rank := outcomeForKind(rec.Kind)
		if rank > bestRank {
			bestRank = rank
			best = outcome
		}
	}
	return best, bestRank > 0
}

func outcomeForKind(kind EventKind) (Outcome, int) {
	switch kind {
	case KindLoaded:
		return OutcomeLoaded, 3
	case KindInvoked:
		return OutcomeInvoked, 2
	case KindLoadFailed:
		return OutcomeLoadFailed, 1
	default:
		return "", 0
	}
}
