package measurement

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// idPattern is the judge-id pattern; measurement ids live in their own
	// namespace but follow the same spelling rules.
	idPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	// unitPattern accepts an opaque, case-sensitive unit label. skill-up never
	// converts units, so the label is only checked for shape.
	unitPattern   = regexp.MustCompile(`^[A-Za-z0-9/%._^*-]{1,32}$`)
	reasonPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

const (
	fieldSchemaVersion = "schema_version"
	fieldProvenance    = "provenance"
	fieldScalars       = "scalars"
	fieldSeries        = "series"
	fieldID            = "id"
	fieldUnit          = "unit"
	fieldValue         = "value"
	fieldAvailability  = "availability"
	fieldReason        = "reason"
	fieldDescription   = "description"
	fieldAxis          = "axis"
	fieldPoints        = "points"
	fieldAt            = "at"
	fieldProducer      = "producer"
	fieldMeasuredAt    = "measured_at"
)

var (
	rootFields       = fieldSet(fieldSchemaVersion, fieldProvenance, fieldScalars, fieldSeries)
	provenanceFields = fieldSet(fieldProducer, "producer_version", fieldMeasuredAt, "subject", "method")
	scalarFields     = fieldSet(fieldID, fieldUnit, fieldValue, fieldAvailability, fieldReason, fieldDescription)
	seriesFields     = fieldSet(fieldID, fieldUnit, fieldDescription, fieldAxis, fieldPoints)
	axisFields       = fieldSet(fieldID, fieldUnit)
	pointFields      = fieldSet(fieldAt, fieldValue, fieldAvailability, fieldReason)
)

func fieldSet(names ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}

// parser validates one decoded measurements object. mask is applied to every
// engine-supplied string before it is checked, so a label that embeds a secret
// either fails its pattern or is stored redacted — never stored verbatim.
type parser struct {
	mask func(string) string
}

// parseObject runs the checks that reject the object as a whole and returns its
// validated provenance and its raw entry lists.
func (p parser) parseObject(root map[string]any) (provenance Provenance, scalars, series []any, rejection *Diagnostic) {
	if path, found := unknownFieldPath(root); found {
		return Provenance{}, nil, nil, rejectObject(CodeUnknownField, path, "")
	}
	if !supportedSchemaVersion(root[fieldSchemaVersion]) {
		return Provenance{}, nil, nil, rejectObject(CodeUnsupportedSchemaVersion, fieldSchemaVersion,
			"schema_version must be the integer "+strconv.Itoa(SchemaVersion))
	}
	provenance, rejection = p.parseProvenance(root[fieldProvenance])
	if rejection != nil {
		return Provenance{}, nil, nil, rejection
	}
	scalars, scalarsOK := entryList(root[fieldScalars])
	series, seriesOK := entryList(root[fieldSeries])
	if !scalarsOK || !seriesOK {
		return Provenance{}, nil, nil, rejectObject(CodeInvalidStructure, "", "scalars and series must be arrays")
	}
	if rejection = checkCounts(scalars, series); rejection != nil {
		return Provenance{}, nil, nil, rejection
	}
	return provenance, scalars, series, nil
}

// unknownFieldPath returns the path of the first object carrying a field
// outside the contract. Objects are visited in a fixed order — the root, then
// provenance, scalars and series by index — so the result does not depend on
// map iteration order.
func unknownFieldPath(root map[string]any) (path string, found bool) {
	if hasUnknownField(root, rootFields) {
		return "", true
	}
	if provenance, ok := root[fieldProvenance].(map[string]any); ok && hasUnknownField(provenance, provenanceFields) {
		return fieldProvenance, true
	}
	scalars, _ := root[fieldScalars].([]any)
	for index, item := range scalars {
		if entry, ok := item.(map[string]any); ok && hasUnknownField(entry, scalarFields) {
			return indexPath(fieldScalars, index), true
		}
	}
	series, _ := root[fieldSeries].([]any)
	for index, item := range series {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if entryPath, entryFound := unknownSeriesFieldPath(indexPath(fieldSeries, index), entry); entryFound {
			return entryPath, true
		}
	}
	return "", false
}

func unknownSeriesFieldPath(path string, entry map[string]any) (unknownPath string, found bool) {
	if hasUnknownField(entry, seriesFields) {
		return path, true
	}
	if axis, ok := entry[fieldAxis].(map[string]any); ok && hasUnknownField(axis, axisFields) {
		return path + "." + fieldAxis, true
	}
	points, _ := entry[fieldPoints].([]any)
	for index, item := range points {
		if point, ok := item.(map[string]any); ok && hasUnknownField(point, pointFields) {
			return indexPath(path+"."+fieldPoints, index), true
		}
	}
	return "", false
}

func hasUnknownField(object map[string]any, allowed map[string]struct{}) bool {
	for name := range object {
		if _, ok := allowed[name]; !ok {
			return true
		}
	}
	return false
}

// supportedSchemaVersion reports whether value is the integer literal of the
// supported version. The literal is compared as text: read as a float64,
// 1.0000000000000001 rounds to 1 and an unsupported version would be stored as
// version 1.
func supportedSchemaVersion(value any) bool {
	number, ok := value.(json.Number)
	return ok && number.String() == strconv.Itoa(SchemaVersion)
}

// parseProvenance validates the engine's provenance block. Length limits apply
// to the text as the engine sent it; the stored text is the masked form.
func (p parser) parseProvenance(value any) (Provenance, *Diagnostic) {
	object, ok := value.(map[string]any)
	if !ok {
		return Provenance{}, rejectObject(CodeInvalidProvenance, fieldProvenance, "provenance is required and must be an object")
	}
	var out Provenance
	fields := []struct {
		name     string
		dest     *string
		maxBytes int
	}{
		{fieldProducer, &out.Producer, 0},
		{"producer_version", &out.ProducerVersion, MaxSubjectBytes},
		{fieldMeasuredAt, &out.MeasuredAt, 0},
		{"subject", &out.Subject, MaxSubjectBytes},
		{"method", &out.Method, MaxMethodBytes},
	}
	for _, field := range fields {
		text, isText := optionalText(object, field.name)
		if !isText {
			return Provenance{}, rejectObject(CodeInvalidProvenance, fieldProvenance+"."+field.name, "must be a string")
		}
		if field.maxBytes > 0 && len(text) > field.maxBytes {
			return Provenance{}, rejectObject(CodeInvalidProvenance, fieldProvenance+"."+field.name,
				"must be at most "+strconv.Itoa(field.maxBytes)+" bytes")
		}
		*field.dest = text
	}
	if strings.TrimSpace(out.Producer) == "" || utf8.RuneCountInString(out.Producer) > MaxProducerChars {
		return Provenance{}, rejectObject(CodeInvalidProvenance, fieldProvenance+"."+fieldProducer,
			"producer is required and must be 1 to "+strconv.Itoa(MaxProducerChars)+" characters")
	}
	for _, field := range fields {
		*field.dest = p.mask(*field.dest)
	}
	if out.MeasuredAt != "" {
		if _, err := time.Parse(time.RFC3339, out.MeasuredAt); err != nil {
			return Provenance{}, rejectObject(CodeInvalidProvenance, fieldProvenance+"."+fieldMeasuredAt, "must be an RFC 3339 timestamp")
		}
	}
	return out, nil
}

// optionalText reads an optional string field. An absent field and a JSON null
// both read as the empty string.
func optionalText(object map[string]any, name string) (text string, ok bool) {
	value, present := object[name]
	if !present || value == nil {
		return "", true
	}
	text, ok = value.(string)
	return text, ok
}

// entryList reads the scalars or series list. An absent field and a JSON null
// both read as an empty list.
func entryList(value any) (items []any, ok bool) {
	if value == nil {
		return nil, true
	}
	items, ok = value.([]any)
	return items, ok
}

// checkCounts enforces the whole-object limits. Points are counted as the
// engine sent them, before any series is validated or rejected.
func checkCounts(scalars, series []any) *Diagnostic {
	if len(scalars)+len(series) > MaxEntries {
		return rejectObject(CodeTooManyEntries, "", "scalars and series together exceed "+strconv.Itoa(MaxEntries)+" entries")
	}
	total := 0
	for _, item := range series {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		points, _ := entry[fieldPoints].([]any)
		total += len(points)
	}
	if total > MaxTotalPoints {
		return rejectObject(CodeTooManyPoints, fieldSeries, "series together exceed "+strconv.Itoa(MaxTotalPoints)+" points")
	}
	return nil
}

// idCounts counts how many entries carry each well-formed id, across scalars
// and series together. An id carried more than once is ambiguous, so every
// entry carrying it is rejected.
func (p parser) idCounts(lists ...[]any) map[string]int {
	counts := make(map[string]int)
	for _, list := range lists {
		for _, item := range list {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if id, valid := p.label(entry[fieldID], idPattern); valid {
				counts[id]++
			}
		}
	}
	return counts
}

// label reads a required string that must match pattern once masked.
func (p parser) label(value any, pattern *regexp.Regexp) (label string, ok bool) {
	raw, isText := value.(string)
	if !isText {
		return "", false
	}
	masked := p.mask(raw)
	return masked, pattern.MatchString(masked)
}

// entryHead is what a scalar and a series have in common.
type entryHead struct {
	id          string
	unit        string
	description string
}

func (p parser) parseHead(path string, entry map[string]any, counts map[string]int) (entryHead, *Diagnostic) {
	id, ok := p.label(entry[fieldID], idPattern)
	if !ok {
		return entryHead{}, rejectEntry(CodeInvalidID, path, "", "")
	}
	if counts[id] > 1 {
		return entryHead{}, rejectEntry(CodeDuplicateID, path, id, "")
	}
	unit, ok := p.label(entry[fieldUnit], unitPattern)
	if !ok {
		return entryHead{}, rejectEntry(CodeInvalidUnit, path, id, "")
	}
	description, ok := optionalText(entry, fieldDescription)
	if !ok {
		return entryHead{}, rejectEntry(CodeInvalidEntry, path, id, "description must be a string")
	}
	if len(description) > MaxDescriptionBytes {
		return entryHead{}, rejectEntry(CodeDescriptionTooLong, path, id, "")
	}
	return entryHead{id: id, unit: unit, description: p.mask(description)}, nil
}

func (p parser) parseScalar(index int, item any, counts map[string]int) (Scalar, *Diagnostic) {
	path := indexPath(fieldScalars, index)
	entry, ok := item.(map[string]any)
	if !ok {
		return Scalar{}, rejectEntry(CodeInvalidEntry, path, "", "entry must be an object")
	}
	head, rejection := p.parseHead(path, entry, counts)
	if rejection != nil {
		return Scalar{}, rejection
	}
	observed, code := p.parseObservation(entry)
	if code != "" {
		return Scalar{}, rejectEntry(code, path, head.id, "")
	}
	return Scalar{
		ID: head.id, Unit: head.unit, Description: head.description,
		Value: observed.value, Availability: observed.availability, Reason: observed.reason,
	}, nil
}

func (p parser) parseSeries(index int, item any, counts map[string]int) (Series, *Diagnostic) {
	path := indexPath(fieldSeries, index)
	entry, ok := item.(map[string]any)
	if !ok {
		return Series{}, rejectEntry(CodeInvalidEntry, path, "", "entry must be an object")
	}
	head, rejection := p.parseHead(path, entry, counts)
	if rejection != nil {
		return Series{}, rejection
	}
	axis, ok := p.parseAxis(entry[fieldAxis])
	if !ok {
		return Series{}, rejectEntry(CodeInvalidAxis, path, head.id, "")
	}
	rawPoints, ok := entry[fieldPoints].([]any)
	if !ok {
		return Series{}, rejectEntry(CodeInvalidEntry, path, head.id, "points must be an array")
	}
	if len(rawPoints) > MaxSeriesPoints {
		return Series{}, rejectEntry(CodeTooManyPoints, path, head.id, "")
	}
	points, defect := p.parsePoints(rawPoints)
	if defect != nil {
		return Series{}, rejectEntry(defect.code, indexPath(path+"."+fieldPoints, defect.index), head.id, defect.detail)
	}
	return Series{ID: head.id, Unit: head.unit, Description: head.description, Axis: axis, Points: points}, nil
}

func (p parser) parseAxis(value any) (Axis, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return Axis{}, false
	}
	id, ok := p.label(object[fieldID], idPattern)
	if !ok {
		return Axis{}, false
	}
	unit, ok := p.label(object[fieldUnit], unitPattern)
	return Axis{ID: id, Unit: unit}, ok
}

// pointDefect describes the first bad point of a series; one bad point rejects
// the series, because a series with a hole no longer means what was measured.
type pointDefect struct {
	index  int
	code   string
	detail string
}

// parsePoints validates the points of one series in order. Positions are
// compared as float64 values, which is how most JSON consumers read numbers.
// Two literals that are distinct as decimals but convert to the same float64
// (9007199254740992 and 9007199254740993) are therefore the same position, and
// the series is rejected rather than stored with two points that such a
// consumer could not tell apart.
func (p parser) parsePoints(rawPoints []any) ([]Point, *pointDefect) {
	points := make([]Point, 0, len(rawPoints))
	previous := math.Inf(-1)
	for index, item := range rawPoints {
		point, at, defect := p.parsePoint(item)
		if defect == nil && at <= previous {
			defect = &pointDefect{code: CodeInvalidPoint, detail: "at must be strictly increasing when read as a float64"}
		}
		if defect != nil {
			defect.index = index
			return nil, defect
		}
		previous = at
		points = append(points, point)
	}
	return points, nil
}

func (p parser) parsePoint(item any) (point Point, at float64, defect *pointDefect) {
	object, ok := item.(map[string]any)
	if !ok {
		return Point{}, 0, &pointDefect{code: CodeInvalidPoint, detail: "point must be an object"}
	}
	position, at, ok := finiteNumber(object[fieldAt])
	if !ok {
		return Point{}, 0, &pointDefect{code: CodeInvalidPoint, detail: "at must be a finite number"}
	}
	observed, code := p.parseObservation(object)
	if code != "" {
		return Point{}, 0, &pointDefect{code: code}
	}
	return Point{At: position, Value: observed.value, Availability: observed.availability, Reason: observed.reason}, at, nil
}

// observation is the value part shared by a scalar and a point.
type observation struct {
	value        json.Number
	availability string
	reason       string
}

// parseObservation applies the value grammar shared by scalars and points: a
// finite number, optionally tagged AVAILABLE, or MISSING with a reason code and
// no value. It returns a diagnostic code when the grammar is violated. A
// missing value is kept as missing; it is never turned into a number.
func (p parser) parseObservation(object map[string]any) (observation, string) {
	availability, code := availabilityOf(object)
	if code != "" {
		return observation{}, code
	}
	rawValue := object[fieldValue]
	switch {
	case availability == AvailabilityMissing && rawValue != nil:
		return observation{}, CodeConflictingValue
	case availability == AvailabilityMissing:
		reason, ok := p.label(object[fieldReason], reasonPattern)
		if !ok {
			return observation{}, CodeInvalidReason
		}
		return observation{availability: AvailabilityMissing, reason: reason}, ""
	case rawValue == nil:
		return observation{}, CodeMissingValue
	case object[fieldReason] != nil:
		return observation{}, CodeInvalidReason
	}
	value, _, ok := finiteNumber(rawValue)
	if !ok {
		return observation{}, CodeInvalidValue
	}
	return observation{value: value, availability: AvailabilityAvailable}, ""
}

func availabilityOf(object map[string]any) (availability, code string) {
	value := object[fieldAvailability]
	if value == nil {
		return "", ""
	}
	text, ok := value.(string)
	if !ok || (text != AvailabilityAvailable && text != AvailabilityMissing) {
		return "", CodeInvalidAvailability
	}
	return text, ""
}

// finiteNumber reports whether value is a JSON number that fits a finite
// float64. It returns the engine's literal so the stored value is exactly what
// was reported.
func finiteNumber(value any) (literal json.Number, parsed float64, ok bool) {
	number, isNumber := value.(json.Number)
	if !isNumber {
		return "", 0, false
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
		return "", 0, false
	}
	return number, parsed, true
}
