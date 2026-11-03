package snapshot

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// edgeEvaluation carries the values a careless encoding loses: a pointer to
// zero (known to be zero, not unknown), a NaN and an infinity, an empty but
// non-nil check table, an empty Fill ladder, and no selected Quote.
func edgeEvaluation(id int64) evaluate.Evaluation {
	ev := evaluation(id, false, 0)
	ev.DriftPerHorizon = f64(0)
	ev.HalfLifeH = f64(math.Inf(1))
	ev.CoverageBid = math.NaN()
	ev.LatestHigh = i64(0)
	ev.LatestLow = nil
	ev.Best.BuyWaitH = f64(0)
	ev.Best.FillH = nil
	ev.Best.Fill.Captured = []float64{}
	ev.Best.SellFill.Captured = nil
	ev.Checks = []evaluate.Check{}
	return ev
}

// fileGeneration is a scored generation whose tiers share their
// measurements, as a cycle's do, except one tier that holds its own.
func fileGeneration() Generation {
	evs := append(evaluations(), edgeEvaluation(5))
	noQuote := evaluation(6, true, 10)
	noQuote.Best = nil
	noQuote.Checks = nil
	evs = append(evs, noQuote)
	own := append(measurements(), evaluate.PrefilterMeasurement{ID: 5, Name: "", PrefilterPath: "1h", Hours: []evaluate.HourMeasurement{}})
	snaps := []*Snapshot{
		New(30, 1_700_000_000_000, measurements(), evs),
		New(60, 1_700_000_000_000, own, evs[:2]),
		New(240, 1_700_000_000_001, measurements(), nil),
	}
	snaps[0].latestObservedAtMs = 1_699_999_940_000
	listed := append(measurements(), evaluate.PrefilterMeasurement{ID: 7, Name: "Unpriced", Limit: 100, PrefilterPath: "1h"})
	return Generation{Number: 42, StartedAtMs: 1_700_000_000_123, CompletedAtMs: 1_700_000_055_456, Snapshots: snaps, Listed: listed}
}

func publishAndLoad(t *testing.T, g Generation) Generation {
	t.Helper()
	dir := t.TempDir()
	if err := PublishGeneration(dir, g); err != nil {
		t.Fatalf("PublishGeneration: %v", err)
	}
	got, err := LoadGeneration(dir)
	if err != nil {
		t.Fatalf("LoadGeneration: %v", err)
	}
	return got
}

func TestGenerationFileRoundTripsEveryField(t *testing.T) {
	want := fileGeneration()
	got := publishAndLoad(t, want)

	if got.Number != want.Number || got.StartedAtMs != want.StartedAtMs || got.CompletedAtMs != want.CompletedAtMs || got.Err != nil {
		t.Errorf("header = %d %d %d %v, want %d %d %d nil", got.Number, got.StartedAtMs, got.CompletedAtMs, got.Err,
			want.Number, want.StartedAtMs, want.CompletedAtMs)
	}
	if canonical(got.Snapshots) != canonical(want.Snapshots) {
		t.Errorf("snapshots differ after the trip:\n got %s\nwant %s", canonical(got.Snapshots), canonical(want.Snapshots))
	}
	if canonical(got.Listed) != canonical(want.Listed) {
		t.Errorf("listed differs after the trip:\n got %s\nwant %s", canonical(got.Listed), canonical(want.Listed))
	}

	// What a request derives must match too, under profiles that disagree
	// about members items, the blacklist and the margin floor.
	profiles := map[string]evaluate.Profile{
		"global":     evaluate.GlobalAdmissionProfile(),
		"template":   personal(t, func(*preferences.Preferences) {}),
		"free":       personal(t, func(p *preferences.Preferences) { p.Members = false }),
		"blacklist":  personal(t, func(p *preferences.Preferences) { p.BlacklistIDs = []int64{blacklisted} }),
		"thin floor": personal(t, func(p *preferences.Preferences) { p.MinNetMargin = 0.05 }),
	}
	for name, p := range profiles {
		for i := range want.Snapshots {
			l := live(p, 10_000_000, 4)
			if g, w := got.Snapshots[i].Recommend(l), want.Snapshots[i].Recommend(l); !reflect.DeepEqual(g, w) {
				t.Errorf("%s tier %d: Recommend differs after the trip:\n got %+v\nwant %+v", name, want.Snapshots[i].Tier(), g, w)
			}
		}
	}
}

func TestGenerationFileKeepsFailedAndPartialOutcomes(t *testing.T) {
	clock := &testClock{}
	clock.ms.Store(1_700_000_000_000)

	failed := publishAndLoad(t, Generation{Number: 3, StartedAtMs: 1, CompletedAtMs: 2, Err: errors.New("wiki unreachable"), Listed: measurements()})
	if failed.Err == nil || failed.Err.Error() != "wiki unreachable" {
		t.Fatalf("failed generation's cause = %v, want wiki unreachable", failed.Err)
	}
	s := NewStore(testTiers, testInterval, clock.now)
	s.Install(failed)
	wantReason(t, s, 30, ReasonSchedulerError)
	if _, err := s.Lookup(30); err == nil || !strings.Contains(err.Error(), "wiki unreachable") {
		t.Errorf("failed generation's lookup = %v, want its cause", err)
	}
	if _, ok := s.View().Measurement(freeItem); !ok {
		t.Error("a failed generation's listed measurements did not survive the trip")
	}

	emptyCause := publishAndLoad(t, Generation{Number: 4, Err: errors.New("")})
	if emptyCause.Err == nil {
		t.Error("a failed generation with an empty cause loaded as scored")
	}

	for name, snaps := range map[string][]*Snapshot{
		"nil tier":     append(tierSet(1_700_000_000_000, 30, 60), nil),
		"missing tier": tierSet(1_700_000_000_000, 30, 60),
	} {
		t.Run(name, func(t *testing.T) {
			partial := publishAndLoad(t, Generation{Number: 5, Snapshots: snaps})
			s := NewStore(testTiers, testInterval, clock.now)
			s.Install(partial)
			wantReason(t, s, 30, ReasonPartialTick)
		})
	}
}

// writeRaw publishes g and returns the bytes of its generation file.
func writeRaw(t *testing.T, g Generation) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := PublishGeneration(dir, g); err != nil {
		t.Fatalf("PublishGeneration: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, generationFileName))
	if err != nil {
		t.Fatal(err)
	}
	return dir, raw
}

func TestLoadGenerationRefusesUnreadableFiles(t *testing.T) {
	dir, raw := writeRaw(t, fileGeneration())
	path := filepath.Join(dir, generationFileName)
	load := func(t *testing.T, b []byte) error {
		t.Helper()
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		g, err := LoadGeneration(dir)
		if err == nil {
			t.Errorf("loaded generation %d from an unreadable file", g.Number)
		}
		return err
	}
	edit := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), raw...)) }

	t.Run("unknown format version", func(t *testing.T) {
		for name, b := range map[string][]byte{
			"revision": edit(func(b []byte) []byte {
				binary.LittleEndian.PutUint32(b[len(fileMagic):], formatRevision+1)
				return b
			}),
			"layout": edit(func(b []byte) []byte { b[len(fileMagic)+4] ^= 0xff; return b }),
			"magic":  edit(func(b []byte) []byte { b[0] = 'X'; return b }),
		} {
			if err := load(t, b); !errors.Is(err, ErrUnknownFormat) {
				t.Errorf("%s: err = %v, want ErrUnknownFormat", name, err)
			}
		}
	})
	t.Run("truncated", func(t *testing.T) {
		for _, n := range []int{0, 3, headerSize - 1, headerSize, headerSize + 10, len(raw) - 5, len(raw) - 1} {
			if err := load(t, raw[:n]); !errors.Is(err, ErrTruncated) {
				t.Errorf("first %d of %d bytes: err = %v, want ErrTruncated", n, len(raw), err)
			}
		}
	})
	t.Run("trailing bytes", func(t *testing.T) {
		if err := load(t, append(append([]byte(nil), raw...), 0)); !errors.Is(err, ErrTrailingBytes) {
			t.Errorf("err = %v, want ErrTrailingBytes", err)
		}
	})
	t.Run("corrupt", func(t *testing.T) {
		if err := load(t, edit(func(b []byte) []byte { b[headerSize+20] ^= 0x01; return b })); !errors.Is(err, ErrCorrupt) {
			t.Errorf("err = %v, want ErrCorrupt", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := LoadGeneration(t.TempDir()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("err = %v, want not-exist", err)
		}
	})
}

func TestPublishGenerationNumbersOnlyIncrease(t *testing.T) {
	dir := t.TempDir()
	if n, err := LastPublished(dir); err != nil || n != 0 {
		t.Fatalf("LastPublished on an empty directory = %d, %v; want 0", n, err)
	}
	if err := PublishGeneration(dir, Generation{Number: 7, Err: errors.New("first")}); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []uint64{7, 3} {
		if err := PublishGeneration(dir, Generation{Number: stale, Err: errors.New("stale")}); err == nil {
			t.Errorf("published generation %d after generation 7", stale)
		}
	}
	if g, err := LoadGeneration(dir); err != nil || g.Number != 7 || g.Err.Error() != "first" {
		t.Errorf("a refused publish replaced the current generation: %d %v %v", g.Number, g.Err, err)
	}
	if err := PublishGeneration(dir, Generation{Number: 8, Err: errors.New("second")}); err != nil {
		t.Fatal(err)
	}
	if n, err := LastPublished(dir); err != nil || n != 8 {
		t.Errorf("LastPublished = %d, %v; want 8", n, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{generationFileName, publishedFileName}; !reflect.DeepEqual(names, want) {
		t.Errorf("directory holds %q, want only %q: a publish left a temporary file behind", names, want)
	}

	if err := os.WriteFile(filepath.Join(dir, publishedFileName), []byte("not a number\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LastPublished(dir); err == nil {
		t.Error("an unreadable published number read as a number")
	}
	if err := PublishGeneration(dir, Generation{Number: 100}); err == nil {
		t.Error("published over an unreadable published number, which could reuse a number")
	}
}

// TestGenerationFileLeavesOutResearchOnlyFields: a `snapshot:"-"` field is
// not part of the layout and decodes as its zero value, so research state
// on a Quote (the joint-paths experiment's paths) neither changes the
// format version of published files nor reaches flip web.
func TestGenerationFileLeavesOutResearchOnlyFields(t *testing.T) {
	var desc strings.Builder
	describe(&desc, reflect.TypeFor[evaluate.Quote](), 0)
	if strings.Contains(desc.String(), "Joint:") {
		t.Errorf("the Quote layout describes its research-only paths:\n%s", desc.String())
	}

	type carrier struct {
		Kept     int64
		Research *int64 `snapshot:"-"`
		After    float64
	}
	c := compile(reflect.TypeFor[carrier]())
	research := int64(7)
	e := &encoder{}
	c.enc(e, reflect.ValueOf(carrier{Kept: 3, Research: &research, After: 1.5}))
	var got carrier
	d := &decoder{b: e.b}
	if err := c.dec(d, reflect.ValueOf(&got).Elem()); err != nil {
		t.Fatal(err)
	}
	if want := (carrier{Kept: 3, After: 1.5}); got != want || d.off != len(e.b) {
		t.Errorf("decoded %+v from %d of %d bytes, want %+v from all of them", got, d.off, len(e.b), want)
	}
}
