package measurement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	keptScalar = `{"id":"kept","unit":"ms","value":1}`
	testAxis   = `"axis":{"id":"requested_context_tokens","unit":"token"}`
)

// document wraps members (the scalars and series fields) in an otherwise valid
// measurements object.
func document(members string) []byte {
	const head = `{"schema_version":1,"provenance":{"producer":"harness"}`
	if members == "" {
		return []byte(head + "}")
	}
	return []byte(head + "," + members + "}")
}

// withProvenance builds a measurements object around one provenance body.
func withProvenance(provenance string) []byte {
	return []byte(`{"schema_version":1,"provenance":` + provenance + `}`)
}

// seriesEntry builds a series named "s" from its remaining fields.
func seriesEntry(fields string) string {
	return `{"id":"s","unit":"tok/s",` + fields + `}`
}

// points renders n valid points at positions 1..n.
func points(n int) string {
	items := make([]string, n)
	for i := range n {
		items[i] = `{"at":` + strconv.Itoa(i+1) + `,"value":1}`
	}
	return "[" + strings.Join(items, ",") + "]"
}

func parseForTest(raw []byte) (*Set, []Diagnostic) {
	return Parse(raw, Options{Engine: "tps-harness", Transport: "local"})
}

func TestParseWorkedExample(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "decode_sweep.json"))
	if err != nil {
		t.Fatalf("read worked example: %v", err)
	}
	got, diagnostics := parseForTest(raw)
	if len(diagnostics) != 0 {
		t.Fatalf("worked example produced diagnostics: %+v", diagnostics)
	}
	timedOut := Point{At: "262144", Availability: AvailabilityMissing, Reason: "request_timed_out"}
	axis := Axis{ID: "requested_context_tokens", Unit: "token"}
	want := &Set{
		SchemaVersion: 1,
		Source:        Source{Engine: "tps-harness", Transport: "local", Trust: TrustEngineReported},
		Provenance: Provenance{
			Producer:        "dsh-eval-harness",
			ProducerVersion: "e90c255",
			MeasuredAt:      "2026-11-17T08:00:00Z",
			Subject:         "provider=example model=example-model (the deployment as measured, not the architecture)",
			Method:          "Streaming requests at nominal context steps; a per-request nonce defeats prefix caching; temperature 0, max_tokens 256; median of 3 repeats per step.",
		},
		Scalars: []Scalar{
			{ID: "baseline_decode_tps", Unit: "tok/s", Value: "200.0", Availability: AvailabilityAvailable, Description: "1/a of the least-squares fit tps(n) = 1/(a + b*n)"},
			{ID: "half_speed_context", Unit: "token", Value: "67000", Availability: AvailabilityAvailable, Description: "context length where the fitted speed is half of baseline"},
		},
		Series: []Series{
			{
				ID: "decode_tps", Unit: "tok/s", Axis: axis,
				Description: "median decode speed at each requested context length",
				Points: []Point{
					{At: "8192", Value: "178.2", Availability: AvailabilityAvailable},
					{At: "16384", Value: "160.7", Availability: AvailabilityAvailable},
					{At: "32768", Value: "134.3", Availability: AvailabilityAvailable},
					{At: "65536", Value: "101.1", Availability: AvailabilityAvailable},
					{At: "131072", Value: "67.7", Availability: AvailabilityAvailable},
					timedOut,
				},
			},
			{
				ID: "observed_input_tokens", Unit: "token", Axis: axis,
				Description: "input tokens the provider reported for each request",
				Points: []Point{
					{At: "8192", Value: "8201", Availability: AvailabilityAvailable},
					{At: "16384", Value: "16390", Availability: AvailabilityAvailable},
					{At: "32768", Value: "32779", Availability: AvailabilityAvailable},
					{At: "65536", Value: "65541", Availability: AvailabilityAvailable},
					{At: "131072", Value: "131080", Availability: AvailabilityAvailable},
					timedOut,
				},
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("worked example mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestParseTreatsAbsentAndNullAsNotSent(t *testing.T) {
	for _, raw := range []string{"", "  \n", "null", " null "} {
		set, diagnostics := parseForTest([]byte(raw))
		if set != nil || diagnostics != nil {
			t.Errorf("Parse(%q) = %+v, %+v; want nil, nil", raw, set, diagnostics)
		}
	}
}

func TestParseAcceptsAnObjectWithoutEntries(t *testing.T) {
	for _, raw := range [][]byte{document(""), document(`"scalars":[],"series":[]`), document(`"scalars":null,"series":null`)} {
		set, diagnostics := parseForTest(raw)
		if set == nil || len(diagnostics) != 0 {
			t.Fatalf("Parse(%s) = %+v, %+v; want an empty set and no diagnostics", raw, set, diagnostics)
		}
		if len(set.Scalars) != 0 || len(set.Series) != 0 || set.Provenance.Producer != "harness" {
			t.Errorf("Parse(%s) = %+v; want only provenance", raw, set)
		}
	}
}

//nolint:funlen // table-driven test cases drive the line count.
func TestParseRejectsTheWholeObject(t *testing.T) {
	tests := []struct {
		name     string
		raw      []byte
		wantCode string
		wantPath string
	}{
		{"array", []byte(`[]`), CodeNotAnObject, ""},
		{"string", []byte(`"text"`), CodeNotAnObject, ""},
		{"number", []byte(`42`), CodeNotAnObject, ""},
		{"boolean", []byte(`true`), CodeNotAnObject, ""},
		{"truncated JSON", []byte(`{"schema_version":1`), CodeInvalidJSON, ""},
		{"trailing value", []byte(`{} {}`), CodeInvalidJSON, ""},
		{"duplicate key at the root", []byte(`{"schema_version":1,"schema_version":1,"provenance":{"producer":"p"}}`), CodeDuplicateKey, ""},
		{"duplicate key in provenance", withProvenance(`{"producer":"p","producer":"q"}`), CodeDuplicateKey, ""},
		{"duplicate key in an entry", document(`"scalars":[{"id":"a","unit":"ms","value":1,"unit":"s"}]`), CodeDuplicateKey, ""},
		{"duplicate key in a point", document(`"series":[` + seriesEntry(testAxis+`,"points":[{"at":1,"value":1,"value":2}]`) + `]`), CodeDuplicateKey, ""},
		{"unknown field at the root", document(`"extra":{}`), CodeUnknownField, ""},
		{"unknown field in provenance", withProvenance(`{"producer":"p","host":"h"}`), CodeUnknownField, "provenance"},
		{"unknown field in a scalar", document(`"scalars":[` + keptScalar + `,{"id":"b","unit":"ms","value":1,"extra":1}]`), CodeUnknownField, "scalars[1]"},
		{"unknown field in a series", document(`"series":[` + seriesEntry(testAxis+`,"points":[],"extra":1`) + `]`), CodeUnknownField, "series[0]"},
		{"unknown field in an axis", document(`"series":[` + seriesEntry(`"axis":{"id":"step","unit":"1","scale":"log"},"points":[]`) + `]`), CodeUnknownField, "series[0].axis"},
		{"unknown field in a point", document(`"series":[` + seriesEntry(testAxis+`,"points":[{"at":1,"value":1},{"at":2,"value":1,"note":"x"}]`) + `]`), CodeUnknownField, "series[0].points[1]"},
		{"schema_version missing", []byte(`{"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version unsupported", []byte(`{"schema_version":2,"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version as a string", []byte(`{"schema_version":"1","provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version null", []byte(`{"schema_version":null,"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version rounding to 1", []byte(`{"schema_version":1.0000000000000001,"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version with a fraction", []byte(`{"schema_version":1.0,"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"schema_version with an exponent", []byte(`{"schema_version":1e0,"provenance":{"producer":"p"}}`), CodeUnsupportedSchemaVersion, "schema_version"},
		{"provenance missing", []byte(`{"schema_version":1}`), CodeInvalidProvenance, "provenance"},
		{"provenance null", withProvenance(`null`), CodeInvalidProvenance, "provenance"},
		{"provenance not an object", withProvenance(`"harness"`), CodeInvalidProvenance, "provenance"},
		{"producer missing", withProvenance(`{}`), CodeInvalidProvenance, "provenance.producer"},
		{"producer empty", withProvenance(`{"producer":""}`), CodeInvalidProvenance, "provenance.producer"},
		{"producer blank", withProvenance(`{"producer":"   "}`), CodeInvalidProvenance, "provenance.producer"},
		{"producer not a string", withProvenance(`{"producer":5}`), CodeInvalidProvenance, "provenance.producer"},
		{"measured_at not RFC 3339", withProvenance(`{"producer":"p","measured_at":"yesterday"}`), CodeInvalidProvenance, "provenance.measured_at"},
		{"method not a string", withProvenance(`{"producer":"p","method":[]}`), CodeInvalidProvenance, "provenance.method"},
		{"scalars not an array", document(`"scalars":{}`), CodeInvalidStructure, ""},
		{"series not an array", document(`"series":"decode_tps"`), CodeInvalidStructure, ""},
		{"nesting too deep", document(`"scalars":[[[[[[[[[1]]]]]]]]]`), CodeInvalidStructure, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, diagnostics := parseForTest(tt.raw)
			if set != nil {
				t.Fatalf("set = %+v; want nil when the whole object is rejected", set)
			}
			want := []Diagnostic{{Scope: ScopeObject, Code: tt.wantCode, Path: tt.wantPath}}
			if !equalIgnoringDetail(diagnostics, want) {
				t.Fatalf("diagnostics = %+v; want %+v", diagnostics, want)
			}
		})
	}
}

// equalIgnoringDetail compares diagnostics on the fields that are part of the
// contract; Detail is a human hint and free to be reworded.
func equalIgnoringDetail(got, want []Diagnostic) bool {
	stripped := make([]Diagnostic, 0, len(got))
	for _, diagnostic := range got {
		diagnostic.Detail = ""
		stripped = append(stripped, diagnostic)
	}
	return slices.Equal(stripped, want)
}

type entryCase struct {
	name     string
	entry    string
	wantCode string
	wantPath string
	wantID   string
}

// runEntryCases checks that each defective entry is rejected alone: the valid
// sibling scalar survives and exactly one entry-scope diagnostic is recorded.
func runEntryCases(t *testing.T, tests []entryCase, build func(entry string) []byte) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, diagnostics := parseForTest(build(tt.entry))
			if set == nil {
				t.Fatalf("set = nil, diagnostics = %+v; an entry defect must not reject the object", diagnostics)
			}
			if len(set.Scalars) != 1 || set.Scalars[0].ID != "kept" || len(set.Series) != 0 {
				t.Errorf("accepted entries = %+v / %+v; want only the valid sibling", set.Scalars, set.Series)
			}
			want := []Diagnostic{{Scope: ScopeEntry, Code: tt.wantCode, Path: tt.wantPath, ID: tt.wantID}}
			if !equalIgnoringDetail(diagnostics, want) {
				t.Errorf("diagnostics = %+v; want %+v", diagnostics, want)
			}
		})
	}
}

//nolint:funlen // table-driven test cases drive the line count.
func TestParseRejectsOnlyTheDefectiveScalar(t *testing.T) {
	const path = "scalars[1]"
	long := strings.Repeat("a", 65)
	tests := []entryCase{
		{"not an object", `5`, CodeInvalidEntry, path, ""},
		{"id missing", `{"unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"id not a string", `{"id":7,"unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"id with upper case", `{"id":"Bad","unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"id starting with a digit", `{"id":"1st","unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"id one past the length limit", `{"id":"` + long + `","unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"unit missing", `{"id":"b","value":1}`, CodeInvalidUnit, path, "b"},
		{"unit empty", `{"id":"b","unit":"","value":1}`, CodeInvalidUnit, path, "b"},
		{"unit with a space", `{"id":"b","unit":"tok per s","value":1}`, CodeInvalidUnit, path, "b"},
		{"unit one past the length limit", `{"id":"b","unit":"` + strings.Repeat("u", 33) + `","value":1}`, CodeInvalidUnit, path, "b"},
		{"description not a string", `{"id":"b","unit":"ms","value":1,"description":5}`, CodeInvalidEntry, path, "b"},
		{"description one past the limit", `{"id":"b","unit":"ms","value":1,"description":"` + strings.Repeat("d", MaxDescriptionBytes+1) + `"}`, CodeDescriptionTooLong, path, "b"},
		{"value as a string", `{"id":"b","unit":"ms","value":"1"}`, CodeInvalidValue, path, "b"},
		{"value as a boolean", `{"id":"b","unit":"ms","value":true}`, CodeInvalidValue, path, "b"},
		{"value as an object", `{"id":"b","unit":"ms","value":{}}`, CodeInvalidValue, path, "b"},
		{"value not finite", `{"id":"b","unit":"ms","value":1e999}`, CodeInvalidValue, path, "b"},
		{"value not finite, negative", `{"id":"b","unit":"ms","value":-1e999}`, CodeInvalidValue, path, "b"},
		{"value together with MISSING", `{"id":"b","unit":"ms","value":1,"availability":"MISSING","reason":"timeout"}`, CodeConflictingValue, path, "b"},
		{"neither value nor MISSING", `{"id":"b","unit":"ms"}`, CodeMissingValue, path, "b"},
		{"null value without MISSING", `{"id":"b","unit":"ms","value":null}`, CodeMissingValue, path, "b"},
		{"AVAILABLE without a value", `{"id":"b","unit":"ms","availability":"AVAILABLE"}`, CodeMissingValue, path, "b"},
		{"availability in lower case", `{"id":"b","unit":"ms","value":1,"availability":"available"}`, CodeInvalidAvailability, path, "b"},
		{"availability not a string", `{"id":"b","unit":"ms","value":1,"availability":1}`, CodeInvalidAvailability, path, "b"},
		{"MISSING without a reason", `{"id":"b","unit":"ms","availability":"MISSING"}`, CodeInvalidReason, path, "b"},
		{"MISSING with a malformed reason", `{"id":"b","unit":"ms","availability":"MISSING","reason":"Timed-Out"}`, CodeInvalidReason, path, "b"},
		{"MISSING with a non-string reason", `{"id":"b","unit":"ms","availability":"MISSING","reason":7}`, CodeInvalidReason, path, "b"},
		{"reason on an available value", `{"id":"b","unit":"ms","value":1,"reason":"ok"}`, CodeInvalidReason, path, "b"},
	}
	runEntryCases(t, tests, func(entry string) []byte {
		return document(`"scalars":[` + keptScalar + `,` + entry + `]`)
	})
}

//nolint:funlen // table-driven test cases drive the line count.
func TestParseRejectsOnlyTheDefectiveSeries(t *testing.T) {
	const path = "series[0]"
	withPoints := func(list string) string { return seriesEntry(testAxis + `,"points":` + list) }
	tests := []entryCase{
		{"not an object", `"decode_tps"`, CodeInvalidEntry, path, ""},
		{"id invalid", `{"id":"S","unit":"tok/s",` + testAxis + `,"points":[]}`, CodeInvalidID, path, ""},
		{"unit invalid", `{"id":"s","unit":"tok per s",` + testAxis + `,"points":[]}`, CodeInvalidUnit, path, "s"},
		{"axis missing", seriesEntry(`"points":[]`), CodeInvalidAxis, path, "s"},
		{"axis not an object", seriesEntry(`"axis":"step","points":[]`), CodeInvalidAxis, path, "s"},
		{"axis id invalid", seriesEntry(`"axis":{"id":"Context","unit":"token"},"points":[]`), CodeInvalidAxis, path, "s"},
		{"axis unit missing", seriesEntry(`"axis":{"id":"step"},"points":[]`), CodeInvalidAxis, path, "s"},
		{"points missing", seriesEntry(testAxis), CodeInvalidEntry, path, "s"},
		{"points not an array", seriesEntry(testAxis + `,"points":{}`), CodeInvalidEntry, path, "s"},
		{"one past the series point limit", withPoints(points(MaxSeriesPoints + 1)), CodeTooManyPoints, path, "s"},
		{"point not an object", withPoints(`[1]`), CodeInvalidPoint, "series[0].points[0]", "s"},
		{"at missing", withPoints(`[{"value":1}]`), CodeInvalidPoint, "series[0].points[0]", "s"},
		{"at as a string", withPoints(`[{"at":"8192","value":1}]`), CodeInvalidPoint, "series[0].points[0]", "s"},
		{"at not finite", withPoints(`[{"at":1e999,"value":1}]`), CodeInvalidPoint, "series[0].points[0]", "s"},
		{"at repeated", withPoints(`[{"at":1,"value":1},{"at":1,"value":2}]`), CodeInvalidPoint, "series[0].points[1]", "s"},
		{"at decreasing", withPoints(`[{"at":1,"value":1},{"at":2,"value":1},{"at":1.5,"value":1}]`), CodeInvalidPoint, "series[0].points[2]", "s"},
		{"point value as a string", withPoints(`[{"at":1,"value":"fast"}]`), CodeInvalidValue, "series[0].points[0]", "s"},
		{"point value not finite", withPoints(`[{"at":1,"value":1},{"at":2,"value":1e999}]`), CodeInvalidValue, "series[0].points[1]", "s"},
		{"point with neither value nor MISSING", withPoints(`[{"at":1}]`), CodeMissingValue, "series[0].points[0]", "s"},
		{"point MISSING without a reason", withPoints(`[{"at":1,"availability":"MISSING"}]`), CodeInvalidReason, "series[0].points[0]", "s"},
		{"point value together with MISSING", withPoints(`[{"at":1,"value":1,"availability":"MISSING","reason":"timeout"}]`), CodeConflictingValue, "series[0].points[0]", "s"},
	}
	runEntryCases(t, tests, func(entry string) []byte {
		return document(`"scalars":[` + keptScalar + `],"series":[` + entry + `]`)
	})
}

func TestParseRejectsEveryEntryCarryingADuplicatedID(t *testing.T) {
	raw := document(`"scalars":[{"id":"x","unit":"ms","value":1},` + keptScalar + `,{"id":"x","unit":"bogus unit","value":2}],` +
		`"series":[{"id":"x","unit":"tok/s",` + testAxis + `,"points":[]}]`)
	set, diagnostics := parseForTest(raw)
	if set == nil || len(set.Scalars) != 1 || set.Scalars[0].ID != "kept" || len(set.Series) != 0 {
		t.Fatalf("set = %+v; want only the uniquely named sibling", set)
	}
	want := []Diagnostic{
		{Scope: ScopeEntry, Code: CodeDuplicateID, Path: "scalars[0]", ID: "x"},
		{Scope: ScopeEntry, Code: CodeDuplicateID, Path: "scalars[2]", ID: "x"},
		{Scope: ScopeEntry, Code: CodeDuplicateID, Path: "series[0]", ID: "x"},
	}
	if !equalIgnoringDetail(diagnostics, want) {
		t.Fatalf("diagnostics = %+v; want %+v", diagnostics, want)
	}
}

func TestParseAllowsAnAxisIDToRepeatAcrossSeries(t *testing.T) {
	raw := document(`"series":[{"id":"a","unit":"ms",` + testAxis + `,"points":` + points(2) + `},{"id":"b","unit":"ms",` + testAxis + `,"points":` + points(2) + `}]`)
	set, diagnostics := parseForTest(raw)
	if set == nil || len(set.Series) != 2 || len(diagnostics) != 0 {
		t.Fatalf("set = %+v, diagnostics = %+v; an axis id is not an entry id", set, diagnostics)
	}
}

// TestParseOrdersSeriesPositionsAsFloat64 pins how positions are compared.
// 9007199254740993 is 2^53+1: it has no float64 of its own and reads as 2^53,
// so it repeats the position before it. The same holds for a decimal that
// differs from its neighbor only past float64 precision. 2^53+2 is the next
// float64, so it is a new position, and its literal is kept as sent.
func TestParseOrdersSeriesPositionsAsFloat64(t *testing.T) {
	withPositions := func(first, second string) []byte {
		return document(`"series":[` + seriesEntry(testAxis+`,"points":[{"at":`+first+`,"value":1},{"at":`+second+`,"value":2}]`) + `]`)
	}

	want := []Diagnostic{{Scope: ScopeEntry, Code: CodeInvalidPoint, Path: "series[0].points[1]", ID: "s"}}
	for _, pair := range [][2]string{
		{"9007199254740992", "9007199254740993"},
		{"0.1", "0.10000000000000000001"},
	} {
		set, diagnostics := parseForTest(withPositions(pair[0], pair[1]))
		if set == nil || len(set.Series) != 0 || !equalIgnoringDetail(diagnostics, want) {
			t.Errorf("at %s then %s: set = %+v, diagnostics = %+v; want the series rejected with %+v", pair[0], pair[1], set, diagnostics, want)
		}
	}

	set, diagnostics := parseForTest(withPositions("9007199254740992", "9007199254740994"))
	if set == nil || len(diagnostics) != 0 || len(set.Series) != 1 || len(set.Series[0].Points) != 2 {
		t.Fatalf("positions distinct as float64: set = %+v, diagnostics = %+v; want the series accepted", set, diagnostics)
	}
	got := []Point{set.Series[0].Points[0], set.Series[0].Points[1]}
	wantPoints := []Point{
		{At: "9007199254740992", Value: "1", Availability: AvailabilityAvailable},
		{At: "9007199254740994", Value: "2", Availability: AvailabilityAvailable},
	}
	if !slices.Equal(got, wantPoints) {
		t.Fatalf("points = %+v; want the engine's literals %+v", got, wantPoints)
	}
}

func TestParseKeepsMissingValuesMissing(t *testing.T) {
	raw := document(`"scalars":[{"id":"ttft","unit":"ms","availability":"MISSING","reason":"not_streamed"},{"id":"retries","unit":"1","value":0}],` +
		`"series":[` + seriesEntry(testAxis+`,"points":[{"at":8192,"value":0.0},{"at":16384,"availability":"MISSING","reason":"request_timed_out"}]`) + `]`)
	set, diagnostics := parseForTest(raw)
	if set == nil || len(diagnostics) != 0 {
		t.Fatalf("set = %+v, diagnostics = %+v", set, diagnostics)
	}
	wantScalars := []Scalar{
		{ID: "ttft", Unit: "ms", Availability: AvailabilityMissing, Reason: "not_streamed"},
		{ID: "retries", Unit: "1", Value: "0", Availability: AvailabilityAvailable},
	}
	wantPoints := []Point{
		{At: "8192", Value: "0.0", Availability: AvailabilityAvailable},
		{At: "16384", Availability: AvailabilityMissing, Reason: "request_timed_out"},
	}
	if !reflect.DeepEqual(set.Scalars, wantScalars) || !reflect.DeepEqual(set.Series[0].Points, wantPoints) {
		t.Fatalf("scalars = %+v, points = %+v", set.Scalars, set.Series[0].Points)
	}

	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{
		`{"id":"ttft","unit":"ms","availability":"MISSING","reason":"not_streamed"}`,
		`{"id":"retries","unit":"1","value":0,"availability":"AVAILABLE"}`,
		`{"at":8192,"value":0.0,"availability":"AVAILABLE"}`,
		`{"at":16384,"availability":"MISSING","reason":"request_timed_out"}`,
	} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("encoded set lacks %s\n%s", want, encoded)
		}
	}
}

func TestParseKeepsNumberLiteralsAndRoundTrips(t *testing.T) {
	raw := document(`"scalars":[{"id":"a","unit":"tok/s","value":200.0},{"id":"b","unit":"token","value":67000},` +
		`{"id":"c","unit":"s","value":-1.5e-3},{"id":"d","unit":"byte","value":9007199254740993}]`)
	set, diagnostics := parseForTest(raw)
	if set == nil || len(diagnostics) != 0 {
		t.Fatalf("set = %+v, diagnostics = %+v", set, diagnostics)
	}
	literals := []string{"200.0", "67000", "-1.5e-3", "9007199254740993"}
	for i, want := range literals {
		if got := set.Scalars[i].Value.String(); got != want {
			t.Errorf("scalar %d value = %s; want the engine's literal %s", i, got, want)
		}
	}

	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Set
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&decoded, set) {
		t.Fatalf("round trip changed the set\n got: %+v\nwant: %+v", &decoded, set)
	}
}

func TestParseTreatsNullFieldsAsOmitted(t *testing.T) {
	raw := []byte(`{"schema_version":1,"provenance":{"producer":"harness","producer_version":null,"measured_at":null,"subject":null,"method":null},` +
		`"scalars":[{"id":"a","unit":"ms","value":1,"availability":null,"reason":null,"description":null},` +
		`{"id":"b","unit":"ms","value":null,"availability":"MISSING","reason":"not_measured"}],"series":null}`)
	set, diagnostics := parseForTest(raw)
	if set == nil || len(diagnostics) != 0 {
		t.Fatalf("set = %+v, diagnostics = %+v", set, diagnostics)
	}
	want := []Scalar{
		{ID: "a", Unit: "ms", Value: "1", Availability: AvailabilityAvailable},
		{ID: "b", Unit: "ms", Availability: AvailabilityMissing, Reason: "not_measured"},
	}
	if !reflect.DeepEqual(set.Scalars, want) {
		t.Fatalf("scalars = %+v; want %+v", set.Scalars, want)
	}
}

func TestParseMasksEngineText(t *testing.T) {
	const secret = "s3cr3t-token-value"
	mask := func(text string) string { return strings.ReplaceAll(text, secret, "***REDACTED***") }
	raw := []byte(`{"schema_version":1,"provenance":{"producer":"harness ` + secret + `","producer_version":"` + secret + `","subject":"key=` + secret + `","method":"used ` + secret + `"},` +
		`"scalars":[{"id":"a","unit":"ms","value":1,"description":"saw ` + secret + `"},` +
		`{"id":"s3cr3t-token-value","unit":"ms","value":1},` +
		`{"id":"c","unit":"` + secret + `","value":1},` +
		`{"id":"d","unit":"ms","availability":"MISSING","reason":"s3cr3t_token_value"}]}`)
	maskReason := func(text string) string {
		return strings.ReplaceAll(mask(text), "s3cr3t_token_value", "***REDACTED***")
	}
	set, diagnostics := Parse(raw, Options{Engine: "e", Transport: "http", Mask: maskReason})
	encoded, err := json.Marshal(struct {
		Set         *Set         `json:"set"`
		Diagnostics []Diagnostic `json:"diagnostics"`
	}{set, diagnostics})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), "s3cr3t_token_value") {
		t.Fatalf("a secret survived masking: %s", encoded)
	}
	wantProvenance := Provenance{
		Producer: "harness ***REDACTED***", ProducerVersion: "***REDACTED***",
		Subject: "key=***REDACTED***", Method: "used ***REDACTED***",
	}
	if set == nil || set.Provenance != wantProvenance {
		t.Fatalf("provenance = %+v; want %+v", set, wantProvenance)
	}
	wantScalars := []Scalar{
		{ID: "a", Unit: "ms", Value: "1", Availability: AvailabilityAvailable, Description: "saw ***REDACTED***"},
		{ID: "c", Unit: "***REDACTED***", Value: "1", Availability: AvailabilityAvailable},
	}
	if !reflect.DeepEqual(set.Scalars, wantScalars) {
		t.Errorf("scalars = %+v; want %+v", set.Scalars, wantScalars)
	}
	wantDiagnostics := []Diagnostic{
		{Scope: ScopeEntry, Code: CodeInvalidID, Path: "scalars[1]"},
		{Scope: ScopeEntry, Code: CodeInvalidReason, Path: "scalars[3]", ID: "d"},
	}
	if !equalIgnoringDetail(diagnostics, wantDiagnostics) {
		t.Errorf("diagnostics = %+v; want %+v", diagnostics, wantDiagnostics)
	}
}

func TestDiagnosticsNeverEchoRejectedText(t *testing.T) {
	const marker = "ENGINE-CONTROLLED-TEXT"
	inputs := [][]byte{
		document(`"scalars":[{"id":"` + marker + `","unit":"ms","value":1}]`),
		document(`"scalars":[{"id":"a","unit":"` + marker + ` unit","value":1}]`),
		document(`"scalars":[{"id":"a","unit":"ms","availability":"MISSING","reason":"` + marker + `"}]`),
		document(`"scalars":[{"id":"a","unit":"ms","value":"` + marker + `"}]`),
		document(`"` + marker + `":1`),
		withProvenance(`{"producer":"p","measured_at":"` + marker + `"}`),
	}
	for _, raw := range inputs {
		_, diagnostics := parseForTest(raw)
		if len(diagnostics) != 1 {
			t.Fatalf("Parse(%s) diagnostics = %+v; want exactly one", raw, diagnostics)
		}
		encoded, err := json.Marshal(diagnostics)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(encoded), marker) {
			t.Errorf("diagnostic echoes rejected engine text: %s", encoded)
		}
	}
}
