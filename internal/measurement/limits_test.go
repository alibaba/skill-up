package measurement

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// paddedDocument returns a valid measurements object of exactly size bytes.
// The padding is JSON whitespace inside the object, which counts toward the
// serialized size the same way any other byte does.
func paddedDocument(size int) []byte {
	doc := document(`"scalars":[` + keptScalar + `]`)
	return append([]byte("{"+strings.Repeat(" ", size-len(doc))), doc[1:]...)
}

// scalarList renders a scalars field holding n uniquely named entries.
func scalarList(n int) string {
	items := make([]string, n)
	for i := range n {
		items[i] = `{"id":"m` + strconv.Itoa(i) + `","unit":"ms","value":1}`
	}
	return `"scalars":[` + strings.Join(items, ",") + `]`
}

// seriesList renders a series field with one uniquely named series per element
// of sizes, holding that many points.
func seriesList(sizes ...int) string {
	items := make([]string, len(sizes))
	for i, size := range sizes {
		items[i] = `{"id":"s` + strconv.Itoa(i) + `","unit":"ms",` + testAxis + `,"points":` + points(size) + `}`
	}
	return `"series":[` + strings.Join(items, ",") + `]`
}

// fullSeriesSizes returns the sizes of enough full series to reach
// MaxTotalPoints exactly, followed by extra.
func fullSeriesSizes(extra ...int) []int {
	sizes := make([]int, 0, MaxTotalPoints/MaxSeriesPoints+len(extra))
	for range MaxTotalPoints / MaxSeriesPoints {
		sizes = append(sizes, MaxSeriesPoints)
	}
	return append(sizes, extra...)
}

func scalarWith(field, value string) []byte {
	return document(`"scalars":[{"id":"a","unit":"ms","value":1,"` + field + `":"` + value + `"}]`)
}

//nolint:funlen // table-driven test cases drive the line count.
func TestParseAcceptsEveryLimitAtItsBoundary(t *testing.T) {
	longID := "a" + strings.Repeat("b", 63)
	longUnit := strings.Repeat("u", 32)
	longReason := "r" + strings.Repeat("e", 63)
	tests := []struct {
		name   string
		raw    []byte
		intact func(set *Set) bool
	}{
		{"payload at the byte limit", paddedDocument(MaxPayloadBytes), func(set *Set) bool {
			return len(set.Scalars) == 1
		}},
		{"entries at the limit", document(scalarList(MaxEntries)), func(set *Set) bool {
			return len(set.Scalars) == MaxEntries
		}},
		{"entries at the limit across both lists", document(scalarList(MaxEntries-1) + `,"series":[` + seriesEntry(testAxis+`,"points":[]`) + `]`), func(set *Set) bool {
			return len(set.Scalars) == MaxEntries-1 && len(set.Series) == 1
		}},
		{"series points at the limit", document(`"series":[` + seriesEntry(testAxis+`,"points":`+points(MaxSeriesPoints)) + `]`), func(set *Set) bool {
			return len(set.Series) == 1 && len(set.Series[0].Points) == MaxSeriesPoints
		}},
		{"result points at the limit", document(seriesList(fullSeriesSizes()...)), func(set *Set) bool {
			return len(set.Series) == MaxTotalPoints/MaxSeriesPoints
		}},
		{"producer at the character limit", withProvenance(`{"producer":"` + strings.Repeat("é", MaxProducerChars) + `"}`), func(set *Set) bool {
			return utf8.RuneCountInString(set.Provenance.Producer) == MaxProducerChars
		}},
		{"producer_version at the byte limit", withProvenance(`{"producer":"p","producer_version":"` + strings.Repeat("v", MaxSubjectBytes) + `"}`), func(set *Set) bool {
			return len(set.Provenance.ProducerVersion) == MaxSubjectBytes
		}},
		{"subject at the byte limit", withProvenance(`{"producer":"p","subject":"` + strings.Repeat("s", MaxSubjectBytes) + `"}`), func(set *Set) bool {
			return len(set.Provenance.Subject) == MaxSubjectBytes
		}},
		{"method at the byte limit", withProvenance(`{"producer":"p","method":"` + strings.Repeat("m", MaxMethodBytes) + `"}`), func(set *Set) bool {
			return len(set.Provenance.Method) == MaxMethodBytes
		}},
		{"description at the byte limit", scalarWith("description", strings.Repeat("d", MaxDescriptionBytes)), func(set *Set) bool {
			return len(set.Scalars) == 1 && len(set.Scalars[0].Description) == MaxDescriptionBytes
		}},
		{"id at the length limit", document(`"scalars":[{"id":"` + longID + `","unit":"ms","value":1}]`), func(set *Set) bool {
			return len(set.Scalars) == 1 && set.Scalars[0].ID == longID
		}},
		{"unit at the length limit", document(`"scalars":[{"id":"a","unit":"` + longUnit + `","value":1}]`), func(set *Set) bool {
			return len(set.Scalars) == 1 && set.Scalars[0].Unit == longUnit
		}},
		{"reason at the length limit", document(`"scalars":[{"id":"a","unit":"ms","availability":"MISSING","reason":"` + longReason + `"}]`), func(set *Set) bool {
			return len(set.Scalars) == 1 && set.Scalars[0].Reason == longReason
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, diagnostics := parseForTest(tt.raw)
			if set == nil || len(diagnostics) != 0 {
				t.Fatalf("a value at its limit was rejected: diagnostics = %+v", diagnostics)
			}
			if !tt.intact(set) {
				t.Fatalf("a value at its limit was altered: %+v", set)
			}
		})
	}
}

func TestParseRejectsOnePastEachWholeObjectLimit(t *testing.T) {
	tests := []struct {
		name     string
		raw      []byte
		wantCode string
		wantPath string
	}{
		{"payload one byte over", paddedDocument(MaxPayloadBytes + 1), CodePayloadTooLarge, ""},
		{"one entry over", document(scalarList(MaxEntries + 1)), CodeTooManyEntries, ""},
		{"one entry over across both lists", document(scalarList(MaxEntries) + `,"series":[` + seriesEntry(testAxis+`,"points":[]`) + `]`), CodeTooManyEntries, ""},
		{"one result point over", document(seriesList(fullSeriesSizes(1)...)), CodeTooManyPoints, "series"},
		{"producer one character over", withProvenance(`{"producer":"` + strings.Repeat("é", MaxProducerChars+1) + `"}`), CodeInvalidProvenance, "provenance.producer"},
		{"producer_version one byte over", withProvenance(`{"producer":"p","producer_version":"` + strings.Repeat("v", MaxSubjectBytes+1) + `"}`), CodeInvalidProvenance, "provenance.producer_version"},
		{"subject one byte over", withProvenance(`{"producer":"p","subject":"` + strings.Repeat("s", MaxSubjectBytes+1) + `"}`), CodeInvalidProvenance, "provenance.subject"},
		{"method one byte over", withProvenance(`{"producer":"p","method":"` + strings.Repeat("m", MaxMethodBytes+1) + `"}`), CodeInvalidProvenance, "provenance.method"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, diagnostics := parseForTest(tt.raw)
			if set != nil {
				t.Fatalf("set = %+v; want nil one past a whole-object limit", set)
			}
			want := []Diagnostic{{Scope: ScopeObject, Code: tt.wantCode, Path: tt.wantPath}}
			if !equalIgnoringDetail(diagnostics, want) {
				t.Fatalf("diagnostics = %+v; want %+v", diagnostics, want)
			}
		})
	}
}

func TestParseRejectsOnePastEachEntryLimit(t *testing.T) {
	const path = "scalars[1]"
	tests := []entryCase{
		{"id one character over", `{"id":"a` + strings.Repeat("b", 64) + `","unit":"ms","value":1}`, CodeInvalidID, path, ""},
		{"unit one character over", `{"id":"b","unit":"` + strings.Repeat("u", 33) + `","value":1}`, CodeInvalidUnit, path, "b"},
		{"reason one character over", `{"id":"b","unit":"ms","availability":"MISSING","reason":"r` + strings.Repeat("e", 64) + `"}`, CodeInvalidReason, path, "b"},
		{"description one byte over", `{"id":"b","unit":"ms","value":1,"description":"` + strings.Repeat("d", MaxDescriptionBytes+1) + `"}`, CodeDescriptionTooLong, path, "b"},
	}
	runEntryCases(t, tests, func(entry string) []byte {
		return document(`"scalars":[` + keptScalar + `,` + entry + `]`)
	})
}
