package backtest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// matrixFixtureStarts is the number of decision starts each buy window steps
// out over a 226h span, both endpoints included: 226h is 904 quarter hours,
// so H=0.25 has 905 starts, and H=1.5 stops at 150 steps (225h).
var matrixFixtureStarts = map[float64]int{0.25: 905, 0.5: 453, 1.5: 151, 2: 114, 2.5: 91, 3: 76}

// matrixFixtureRate gives every span and pair a distinct gp/slot-hr, so a
// renderer that misplaced a cell would print the wrong value in its slot.
func matrixFixtureRate(spanIdx, hIdx, sIdx int) float64 {
	return float64(1000*(spanIdx+1) + 10*hIdx + sIdx)
}

// validMatrixCells builds both requested spans with every pair once, each
// cell consistent with the shared admission and universe of its span.
func validMatrixCells(t *testing.T) []horizonMatrixCell {
	t.Helper()
	if got := horizonMatrixSpans[0].LastDecisionTS - horizonMatrixSpans[0].StartTS; got != 226*3600 {
		t.Fatalf("fixture assumes 226h spans, span-1 is %ds", got)
	}
	var cells []horizonMatrixCell
	for spanIdx, span := range horizonMatrixSpans {
		universe := "universe-" + span.Name
		admission := AdmissionSummary{FirstEpoch: span.StartTS, LastEpoch: span.LastDecisionTS, Epochs: 227,
			MinItems: 40, MaxItems: 60, SHA256: "admission-" + span.Name}
		for hIdx, h := range horizonMatrixWindows {
			starts, ok := matrixFixtureStarts[h]
			if !ok {
				t.Fatalf("no fixture start count for H=%g", h)
			}
			for sIdx, s := range horizonMatrixWindows {
				rate := matrixFixtureRate(spanIdx, hIdx, sIdx)
				adm := admission
				cells = append(cells, horizonMatrixCell{
					Identity: horizonMatrixIdentity{Span: span, HorizonHours: h, SellWindowHours: s},
					Result: Result{
						StartTS: span.StartTS, LastDecisionTS: span.LastDecisionTS,
						EndTS: span.StartTS + int64(starts-1)*int64(h*3600), StepHours: h, Cycles: starts,
						MaxWindowTS: span.EndTS, UniverseSize: 75, UniverseSHA256: &universe, Admission: &adm,
						Total:     rate * 10,
						Economics: Economics{OccupiedSlotHours: 10, RealizedGPPerSlotHour: &rate},
					},
				})
			}
		}
	}
	return cells
}

func matrixFixtureSetup(t *testing.T) horizonMatrixSetup {
	return horizonMatrixSetup{OutDir: t.TempDir(), Commit: "fixture", Universe: UniversePrefilter,
		UniverseName: "prefilter", Workers: 1}
}

func matrixCellIndex(t *testing.T, cells []horizonMatrixCell, span string, h, s float64) int {
	t.Helper()
	for i, c := range cells {
		if c.Identity.Span.Name == span && c.Identity.HorizonHours == h && c.Identity.SellWindowHours == s {
			return i
		}
	}
	t.Fatalf("fixture has no %s H=%g S=%g", span, h, s)
	return -1
}

// renderedSpanRates reads the gp/slot-hr matrix printed under a span heading.
func renderedSpanRates(t *testing.T, report, span string) map[[2]float64]float64 {
	t.Helper()
	_, section, ok := strings.Cut(report, "## "+span+"\n")
	if !ok {
		t.Fatalf("report has no %s section", span)
	}
	section, _, _ = strings.Cut(section, "Cycle counts")
	rates := map[[2]float64]float64{}
	for _, line := range strings.Split(section, "\n") {
		fields := strings.Split(strings.Trim(line, "| "), "|")
		if len(fields) != len(horizonMatrixWindows)+1 {
			continue
		}
		h, err := strconv.ParseFloat(strings.TrimSpace(fields[0]), 64)
		if err != nil {
			continue
		}
		for i, s := range horizonMatrixWindows {
			v, err := strconv.ParseFloat(strings.TrimSpace(fields[i+1]), 64)
			if err != nil {
				t.Fatalf("%s H=%g S=%g rate %q: %v", span, h, s, fields[i+1], err)
			}
			rates[[2]float64{h, s}] = v
		}
	}
	return rates
}

func TestPublishHorizonMatrixRendersCompleteSpansInAnyOrder(t *testing.T) {
	cells := validMatrixCells(t)
	for i, j := 0, len(cells)-1; i < j; i, j = i+1, j-1 {
		cells[i], cells[j] = cells[j], cells[i]
	}
	setup := matrixFixtureSetup(t)
	report, err := publishHorizonMatrix(setup, cells)
	if err != nil {
		t.Fatalf("complete matrix rejected: %v", err)
	}
	for _, name := range []string{"summary.json", "summary.md"} {
		if _, err := os.Stat(filepath.Join(setup.OutDir, name)); err != nil {
			t.Errorf("%s not written: %v", name, err)
		}
	}
	for spanIdx, span := range horizonMatrixSpans {
		rates := renderedSpanRates(t, report, span.Name)
		if len(rates) != len(horizonMatrixWindows)*len(horizonMatrixWindows) {
			t.Fatalf("%s rendered %d rates, want 36", span.Name, len(rates))
		}
		for hIdx, h := range horizonMatrixWindows {
			for sIdx, s := range horizonMatrixWindows {
				if got, want := rates[[2]float64{h, s}], matrixFixtureRate(spanIdx, hIdx, sIdx); got != want {
					t.Errorf("%s H=%g S=%g rendered %v, want %v", span.Name, h, s, got, want)
				}
			}
		}
	}
}

// TestVerifyHorizonMatrixRejectsIncompleteOrInconsistentCells holds each span
// at 36 cells and keeps every mutated cell consistent with the checks the
// matrix validator had before it checked the requested pairs and grid: those
// retained checks still accept each input, so only the new checks can stop it.
func TestVerifyHorizonMatrixRejectsIncompleteOrInconsistentCells(t *testing.T) {
	span := horizonMatrixSpans[0].Name
	quarterRow := func(t *testing.T, cells []horizonMatrixCell, mutate func(*Result)) {
		t.Helper()
		for _, s := range horizonMatrixWindows {
			mutate(&cells[matrixCellIndex(t, cells, span, 0.25, s)].Result)
		}
	}
	cases := []struct {
		name   string
		mutate func(*testing.T, []horizonMatrixCell)
	}{
		{"duplicate replaces a required pair", func(t *testing.T, cells []horizonMatrixCell) {
			cells[matrixCellIndex(t, cells, span, 3, 3)] = cells[matrixCellIndex(t, cells, span, 0.25, 0.25)]
		}},
		{"unrequested four-hour sell window", func(t *testing.T, cells []horizonMatrixCell) {
			cells[matrixCellIndex(t, cells, span, 3, 3)].Identity.SellWindowHours = 4
		}},
		{"every final quarter-hour start one second early", func(t *testing.T, cells []horizonMatrixCell) {
			quarterRow(t, cells, func(r *Result) { r.EndTS-- })
		}},
		{"904 quarter-hour starts between the original endpoints", func(t *testing.T, cells []horizonMatrixCell) {
			quarterRow(t, cells, func(r *Result) { r.Cycles = 904 })
		}},
		{"present but empty universe identity", func(t *testing.T, cells []horizonMatrixCell) {
			empty := ""
			for i := range cells {
				if cells[i].Identity.Span.Name == span {
					cells[i].Result.UniverseSHA256 = &empty
				}
			}
		}},
		{"present but empty admission identity", func(t *testing.T, cells []horizonMatrixCell) {
			for i := range cells {
				if cells[i].Identity.Span.Name == span {
					cells[i].Result.Admission.SHA256 = ""
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cells := validMatrixCells(t)
			tc.mutate(t, cells)
			if err := verifyHorizonMatrixComparability(UniversePrefilter, cells); err != nil {
				t.Fatalf("retained checks reject the input, so it does not isolate the new checks: %v", err)
			}
			setup := matrixFixtureSetup(t)
			if _, err := publishHorizonMatrix(setup, cells); err == nil {
				t.Fatal("invalid matrix published")
			}
			entries, err := os.ReadDir(setup.OutDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("rejected matrix wrote %d files", len(entries))
			}
		})
	}
}

func TestVerifyHorizonMatrixRetainsComparabilityChecks(t *testing.T) {
	span := horizonMatrixSpans[0].Name
	cases := []struct {
		name   string
		mutate func(*Result)
	}{
		{"admission differs", func(r *Result) { r.Admission.MaxItems++ }},
		{"window beyond the common end", func(r *Result) { r.MaxWindowTS++ }},
		{"no realized Slot-hour rate", func(r *Result) { r.Economics.RealizedGPPerSlotHour = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cells := validMatrixCells(t)
			tc.mutate(&cells[matrixCellIndex(t, cells, span, 2, 1.5)].Result)
			if err := verifyHorizonMatrix(UniversePrefilter, cells); err == nil {
				t.Fatal("inconsistent matrix accepted")
			}
		})
	}
}
