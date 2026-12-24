// Package measurement validates and models the optional runtime measurements a
// custom engine reports in its SessionResult.
//
// Measurements describe what happened during execution — decode throughput at
// given context lengths, time to first token, and the like. They are
// informational and never take part in grading. The engine is untrusted, so the
// payload is parsed strictly: a defect in the object as a whole rejects all of
// it, a defect in one entry rejects only that entry, and every rejection leaves
// a Diagnostic. Nothing is truncated, clamped, or defaulted to zero.
package measurement

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// SchemaVersion is the only measurements schema version this build accepts.
const SchemaVersion = 1

// Size limits. Exceeding one rejects the whole object or the entry concerned;
// see the limit table in docs/design/custom-engine.md.
const (
	// MaxPayloadBytes caps the serialized measurements object.
	MaxPayloadBytes = 1 << 20
	// MaxEntries caps scalars and series taken together.
	MaxEntries = 64
	// MaxSeriesPoints caps the points of one series.
	MaxSeriesPoints = 1000
	// MaxTotalPoints caps the points of all series in one result.
	MaxTotalPoints = 10000
	// MaxProducerChars caps provenance.producer, counted in characters.
	MaxProducerChars = 64
	// MaxSubjectBytes caps provenance.subject and provenance.producer_version.
	MaxSubjectBytes = 512
	// MaxMethodBytes caps provenance.method.
	MaxMethodBytes = 2 << 10
	// MaxDescriptionBytes caps the description of one entry.
	MaxDescriptionBytes = 256
)

// Availability states of a scalar or a series point.
const (
	// AvailabilityAvailable marks an entry or point that carries a value.
	AvailabilityAvailable = "AVAILABLE"
	// AvailabilityMissing marks an entry or point whose value is absent.
	AvailabilityMissing = "MISSING"
)

// TrustEngineReported marks values skill-up recorded without verifying them.
const TrustEngineReported = "engine_reported"

// Diagnostic scopes: how much one rejection removed.
const (
	// ScopeObject means the whole measurements object was rejected.
	ScopeObject = "object"
	// ScopeEntry means one scalar or one series was rejected.
	ScopeEntry = "entry"
)

// Diagnostic codes. They are part of the result.json contract.
const (
	// CodeInvalidJSON reports a value that is not well-formed JSON.
	CodeInvalidJSON = "invalid_json"
	// CodePayloadTooLarge reports an object over MaxPayloadBytes.
	CodePayloadTooLarge = "payload_too_large"
	// CodeNotAnObject reports a measurements value that is not a JSON object.
	CodeNotAnObject = "not_an_object"
	// CodeDuplicateKey reports a JSON object that repeats a key, at any level.
	CodeDuplicateKey = "duplicate_key"
	// CodeUnknownField reports a field outside the contract, at any level.
	CodeUnknownField = "unknown_field"
	// CodeInvalidStructure reports a list that is not an array, or nesting
	// deeper than the contract allows.
	CodeInvalidStructure = "invalid_structure"
	// CodeUnsupportedSchemaVersion reports a missing or unsupported schema_version.
	CodeUnsupportedSchemaVersion = "unsupported_schema_version"
	// CodeInvalidProvenance reports a missing or invalid provenance block.
	CodeInvalidProvenance = "invalid_provenance"
	// CodeTooManyEntries reports more than MaxEntries entries.
	CodeTooManyEntries = "too_many_entries"
	// CodeTooManyPoints reports a series over MaxSeriesPoints (entry scope) or
	// a result over MaxTotalPoints (object scope).
	CodeTooManyPoints = "too_many_points"
	// CodeInvalidEntry reports an entry that is not an object or that carries a
	// field of the wrong type.
	CodeInvalidEntry = "invalid_entry"
	// CodeInvalidID reports a missing id or one outside the id pattern.
	CodeInvalidID = "invalid_id"
	// CodeDuplicateID reports an id carried by more than one entry.
	CodeDuplicateID = "duplicate_id"
	// CodeInvalidUnit reports a missing unit or one outside the unit pattern.
	CodeInvalidUnit = "invalid_unit"
	// CodeDescriptionTooLong reports a description over MaxDescriptionBytes.
	CodeDescriptionTooLong = "description_too_long"
	// CodeInvalidValue reports a value that is not a finite JSON number.
	CodeInvalidValue = "invalid_value"
	// CodeInvalidAvailability reports an availability other than AVAILABLE or MISSING.
	CodeInvalidAvailability = "invalid_availability"
	// CodeConflictingValue reports a value given together with MISSING.
	CodeConflictingValue = "conflicting_value"
	// CodeMissingValue reports an entry or point with neither a value nor MISSING.
	CodeMissingValue = "missing_value"
	// CodeInvalidReason reports MISSING without a valid reason code, or a
	// reason attached to an available value.
	CodeInvalidReason = "invalid_reason"
	// CodeInvalidAxis reports a series without a valid axis id and unit.
	CodeInvalidAxis = "invalid_axis"
	// CodeInvalidPoint reports a point that is not an object, or whose position
	// is not a finite number strictly greater than the previous one.
	CodeInvalidPoint = "invalid_point"
)

// Set is the validated set of measurements one SessionResult reported.
type Set struct {
	SchemaVersion int        `json:"schema_version"`
	Source        Source     `json:"source"`
	Provenance    Provenance `json:"provenance"`
	Scalars       []Scalar   `json:"scalars,omitempty"`
	Series        []Series   `json:"series,omitempty"`
}

// Source is recorded by skill-up: the engine and transport that delivered the
// measurements. Trust is always TrustEngineReported, because skill-up does not
// verify what an engine measured.
type Source struct {
	Engine    string `json:"engine"`
	Transport string `json:"transport"`
	Trust     string `json:"trust"`
}

// Provenance is the engine's own account of how the values were produced.
type Provenance struct {
	Producer        string `json:"producer"`
	ProducerVersion string `json:"producer_version,omitempty"`
	MeasuredAt      string `json:"measured_at,omitempty"`
	Subject         string `json:"subject,omitempty"`
	Method          string `json:"method,omitempty"`
}

// Scalar is one value for the whole session, or for the turn that reported it.
// Value keeps the engine's number literal and is empty when Availability is
// AvailabilityMissing.
type Scalar struct {
	ID           string      `json:"id"`
	Unit         string      `json:"unit"`
	Value        json.Number `json:"value,omitempty"`
	Availability string      `json:"availability"`
	Reason       string      `json:"reason,omitempty"`
	Description  string      `json:"description,omitempty"`
}

// Series is an ordered list of points along a declared axis.
type Series struct {
	ID          string  `json:"id"`
	Unit        string  `json:"unit"`
	Description string  `json:"description,omitempty"`
	Axis        Axis    `json:"axis"`
	Points      []Point `json:"points"`
}

// Axis names what a series is measured along.
type Axis struct {
	ID   string `json:"id"`
	Unit string `json:"unit"`
}

// Point is one step of a series. At is its position on the axis. It keeps the
// engine's literal, but positions are ordered as float64 values: two literals
// that convert to the same float64 are the same position.
type Point struct {
	At           json.Number `json:"at"`
	Value        json.Number `json:"value,omitempty"`
	Availability string      `json:"availability"`
	Reason       string      `json:"reason,omitempty"`
}

// Diagnostic records one rejection. Path locates it inside the measurements
// object (series[0].points[3]); ID is the rejected entry's id when that id is
// itself valid. No field ever echoes engine-supplied text that failed
// validation.
type Diagnostic struct {
	Scope  string `json:"scope"`
	Code   string `json:"code"`
	Path   string `json:"path,omitempty"`
	ID     string `json:"id,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Options carries what skill-up knows about the engine that reported.
type Options struct {
	// Engine is the configured engine name, recorded as the source.
	Engine string
	// Transport is the custom engine transport that delivered the result.
	Transport string
	// Mask redacts secrets from engine-supplied text before it is validated or
	// stored. Nil leaves text unchanged.
	Mask func(string) string
}

// Parse validates the raw measurements value of a SessionResult.
//
// It returns the accepted measurements — nil when the engine sent none or when
// the object as a whole was rejected — and one Diagnostic per rejection. A JSON
// null counts as "not sent", the same as an omitted field.
func Parse(raw []byte, opts Options) (*Set, []Diagnostic) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) > MaxPayloadBytes {
		return nil, []Diagnostic{*rejectObject(CodePayloadTooLarge, "",
			"serialized measurements exceed "+strconv.Itoa(MaxPayloadBytes)+" bytes")}
	}
	tree, err := decodeStrict(trimmed)
	if err != nil {
		return nil, []Diagnostic{*rejectObject(decodeErrorCode(err), "", "")}
	}
	root, ok := tree.(map[string]any)
	if !ok {
		return nil, []Diagnostic{*rejectObject(CodeNotAnObject, "", "")}
	}

	p := parser{mask: opts.Mask}
	if p.mask == nil {
		p.mask = func(text string) string { return text }
	}
	provenance, scalars, series, rejection := p.parseObject(root)
	if rejection != nil {
		return nil, []Diagnostic{*rejection}
	}

	set := &Set{
		SchemaVersion: SchemaVersion,
		Source:        Source{Engine: opts.Engine, Transport: opts.Transport, Trust: TrustEngineReported},
		Provenance:    provenance,
	}
	var diagnostics []Diagnostic
	counts := p.idCounts(scalars, series)
	for index, item := range scalars {
		scalar, entryRejection := p.parseScalar(index, item, counts)
		if entryRejection != nil {
			diagnostics = append(diagnostics, *entryRejection)
			continue
		}
		set.Scalars = append(set.Scalars, scalar)
	}
	for index, item := range series {
		entry, entryRejection := p.parseSeries(index, item, counts)
		if entryRejection != nil {
			diagnostics = append(diagnostics, *entryRejection)
			continue
		}
		set.Series = append(set.Series, entry)
	}
	return set, diagnostics
}

func rejectObject(code, path, detail string) *Diagnostic {
	return &Diagnostic{Scope: ScopeObject, Code: code, Path: path, Detail: detail}
}

func rejectEntry(code, path, id, detail string) *Diagnostic {
	return &Diagnostic{Scope: ScopeEntry, Code: code, Path: path, ID: id, Detail: detail}
}

func indexPath(list string, index int) string {
	return list + "[" + strconv.Itoa(index) + "]"
}
