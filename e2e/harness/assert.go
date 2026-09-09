package harness

import (
	"encoding/csv"
	"math"
	"strconv"
	"strings"
	"testing"
)

// approximatelyEqual is the pure predicate ApproxEqual reports through. It
// requires got, want, and eps all be finite and eps nonnegative, then
// checks |got-want| <= eps. NaN and infinity are rejected outright rather
// than given special-case handling: no current e2e call expects either, so
// one appearing here is always a bug to surface, not a value to wave
// through. A caller that intentionally needs to assert a NaN/infinity
// result should use an explicit check for that representation instead of
// this helper.
func approximatelyEqual(got, want, eps float64) bool {
	if math.IsNaN(got) || math.IsNaN(want) || math.IsNaN(eps) {
		return false
	}
	if math.IsInf(got, 0) || math.IsInf(want, 0) || math.IsInf(eps, 0) {
		return false
	}
	if eps < 0 {
		return false
	}
	return math.Abs(got-want) <= eps
}

// ApproxEqual fails the test unless |got-want| <= eps. Use this instead of
// exact float equality for anything computed via quantile estimators,
// Wilson bounds, etc. against a golden -- the e2e bar is "ordering +
// tolerance," never byte-equality, since floating point arithmetic can
// legitimately diverge in the last few bits depending on evaluation order.
func ApproxEqual(t *testing.T, got, want, eps float64, msgAndArgs ...string) {
	t.Helper()
	if approximatelyEqual(got, want, eps) {
		return
	}
	msg := "ApproxEqual"
	if len(msgAndArgs) > 0 {
		msg = strings.Join(msgAndArgs, " ")
	}
	t.Errorf("%s: got %v, want %v (eps %v, diff %v)", msg, got, want, eps, math.Abs(got-want))
}

// SameOrder fails the test unless got and want are the same slice of ids in
// the same order -- the shortlist-parity bar (item ids + order must match).
func SameOrder(t *testing.T, got, want []int, msgAndArgs ...string) {
	t.Helper()
	msg := "SameOrder"
	if len(msgAndArgs) > 0 {
		msg = strings.Join(msgAndArgs, " ")
	}
	if len(got) != len(want) {
		t.Errorf("%s: length mismatch: got %v (len %d), want %v (len %d)", msg, got, len(got), want, len(want))
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s: mismatch at index %d: got %v, want %v", msg, i, got, want)
			return
		}
	}
}

// ParseCSV turns CLI CSV output (e.g. `flip run --csv`, `flip grade --csv`)
// into a slice of column-name -> value maps, one per data row. Fails the
// test on a malformed CSV (ragged rows) rather than silently truncating.
func ParseCSV(t *testing.T, csvText string) []map[string]string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(csvText))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v\ninput:\n%s", err, csvText)
	}
	if len(records) == 0 {
		return nil
	}
	header := records[0]
	out := make([]map[string]string, 0, len(records)-1)
	for _, row := range records[1:] {
		if len(row) != len(header) {
			t.Fatalf("CSV row has %d fields, header has %d: %v", len(row), len(header), row)
		}
		m := make(map[string]string, len(header))
		for i, col := range header {
			m[col] = row[i]
		}
		out = append(out, m)
	}
	return out
}

// CSVHeader returns just the header row of CSV output, for exact
// column-list assertions (e.g. "22-col CSV header exact").
func CSVHeader(t *testing.T, csvText string) []string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(csvText))
	header, err := r.Read()
	if err != nil {
		t.Fatalf("read CSV header: %v\ninput:\n%s", err, csvText)
	}
	return header
}

// MustParseFloat parses s as a float64, failing the test on error --
// convenience for pulling a numeric field out of a ParseCSV row map.
func MustParseFloat(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("parse float %q: %v", s, err)
	}
	return f
}

// MustParseInt parses s as an int64, failing the test on error.
func MustParseInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("parse int %q: %v", s, err)
	}
	return n
}
