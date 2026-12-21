package backtest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

func TestScheduleSHA256IsCanonical(t *testing.T) {
	const first = int64(100 * 3600)
	last := first + 2*bucketSeconds1h
	epochs := hourlyEpochs(first, last)
	schedule := map[int64][]int64{
		first:                     {9, 2},
		first + bucketSeconds1h:   {}, // empty epochs are hashed
		first + 2*bucketSeconds1h: {7},
	}
	got1 := scheduleSHA256(epochs, schedule)
	got2 := scheduleSHA256(epochs, map[int64][]int64{
		first + 2*bucketSeconds1h: {7},
		first:                     {9, 2},
	})
	if got1 != got2 {
		t.Fatalf("same schedule hashed differently: %s != %s", got1, got2)
	}
	if got3 := scheduleSHA256(epochs, schedule); got3 != got1 {
		t.Fatalf("repeated call hashed differently: %s != %s", got3, got1)
	}
	if len(got1) != 64 {
		t.Fatalf("SHA-256 hex length = %d, want 64", len(got1))
	}
	reordered := map[int64][]int64{
		first:                     {2, 9},
		first + 2*bucketSeconds1h: {7},
	}
	if got := scheduleSHA256(epochs, reordered); got == got1 {
		t.Fatal("changing one epoch's item order did not change the schedule hash")
	}
	filledEmptyEpoch := map[int64][]int64{
		first:                     {9, 2},
		first + bucketSeconds1h:   {1},
		first + 2*bucketSeconds1h: {7},
	}
	if got := scheduleSHA256(epochs, filledEmptyEpoch); got == got1 {
		t.Fatal("changing an empty epoch did not change the schedule hash")
	}
	// An epoch the caller does not enumerate is not in the identity, which is
	// why both DB modes must hash the epoch list hourlyEpochs produced for the
	// schedule itself rather than one derived some other way.
	if got := scheduleSHA256(hourlyEpochs(first, first+bucketSeconds1h), schedule); got == got1 {
		t.Fatal("dropping the last epoch did not change the schedule hash")
	}
}

// TestScheduleSHA256ByteLayoutIsFrozen pins the hash's byte layout against an
// independently written stream, not against a value this package produced.
// The layout is a contract with the sweep logs: the prefilter schedule hashes
// they record name schedules that must still hash the same way, in both
// universe modes.
func TestScheduleSHA256ByteLayoutIsFrozen(t *testing.T) {
	const first = int64(1786597200)
	last := first + 2*bucketSeconds1h
	schedule := map[int64][]int64{
		first:                     {560, 561},
		first + bucketSeconds1h:   {},
		first + 2*bucketSeconds1h: {561},
	}

	// Written by hand, in the order the contract states: for each epoch in
	// ascending order, the epoch, then the count, then the IDs -- all 8-byte
	// big-endian two's complement.
	var stream []byte
	put := func(v int64) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(v))
		stream = append(stream, b[:]...)
	}
	for _, epoch := range []int64{first, first + bucketSeconds1h, first + 2*bucketSeconds1h} {
		put(epoch)
		put(int64(len(schedule[epoch])))
		for _, id := range schedule[epoch] {
			put(id)
		}
	}
	sum := sha256.Sum256(stream)
	want := hex.EncodeToString(sum[:])

	if got := scheduleSHA256(hourlyEpochs(first, last), schedule); got != want {
		t.Fatalf("schedule hash byte layout changed: got %s, want %s", got, want)
	}
}

func seedAdmissionRow(t *testing.T, st *store.Store, ts, itemID, high, low, volume int64) {
	t.Helper()
	if _, err := st.InsertWindow(ts, map[int64]store.Row{
		itemID: {
			AvgHighPrice: &high, AvgLowPrice: &low,
			HighPriceVolume: volume, LowPriceVolume: volume,
		},
	}); err != nil {
		t.Fatalf("seed item %d at %d: %v", itemID, ts, err)
	}
}

func TestHistoricalAdmissionIsCausalAndUsesRealOneHourFallback(t *testing.T) {
	st, _ := newTestStore(t)
	defer st.Close()
	const epoch = int64(500 * 3600)

	// Item 1 has 23 history hours and a passing final hour, so epoch uses
	// the 1h fallback. Item 2 also has 23 hours but none in the final hour,
	// so its real historical fallback is absent and it fails.
	for n := int64(23); n >= 1; n-- {
		seedAdmissionRow(t, st, epoch-n*bucketSeconds1h, 1, 200, 100, 500)
	}
	for n := int64(24); n >= 2; n-- {
		seedAdmissionRow(t, st, epoch-n*bucketSeconds1h, 2, 200, 100, 500)
	}
	// Item 4 competes with item 1 in the same fallback hour and wins topN.
	// Its nil mapping limit must survive as DefaultBuyLimit metadata.
	seedAdmissionRow(t, st, epoch-bucketSeconds1h, 4, 300, 100, 500)
	// This extreme passing row starts exactly at the decision epoch. It must
	// be invisible at epoch and visible to the next epoch's fallback.
	seedAdmissionRow(t, st, epoch, 3, 10_000, 100, 500)

	cache, err := st.LoadHourlyCache(
		epoch-int64(evaluate.PrefilterWindowHours*3600),
		epoch+bucketSeconds1h,
		evaluate.PrefilterBidQuantile,
	)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}
	limit := int64(1000)
	mapping := []evaluate.MappingItem{
		{ID: 1, Name: "thin passing", Limit: &limit},
		{ID: 2, Name: "thin missing fallback", Limit: &limit},
		{ID: 3, Name: "boundary row", Limit: &limit},
		{ID: 4, Name: "default limit", Limit: nil},
	}
	cfg := config.Default()
	got, err := buildHistoricalAdmission(cache, mapping, 1, &cfg, epoch, epoch+bucketSeconds1h, []int64{1, 2, 3, 4}, false, nil)
	if err != nil {
		t.Fatalf("buildHistoricalAdmission: %v", err)
	}
	if want := []int64{4}; !reflect.DeepEqual(got.byEpoch[epoch], want) {
		t.Fatalf("admission at h = %v, want %v; ts==h must be excluded", got.byEpoch[epoch], want)
	}
	if want := []int64{3}; !reflect.DeepEqual(got.byEpoch[epoch+bucketSeconds1h], want) {
		t.Fatalf("admission at h+1 = %v, want %v; ts==h must be visible", got.byEpoch[epoch+bucketSeconds1h], want)
	}
	if got.meta[4].Limit != evaluate.DefaultBuyLimit {
		t.Fatalf("nil limit resolved to %d, want DefaultBuyLimit %d", got.meta[4].Limit, evaluate.DefaultBuyLimit)
	}
	if want := []int64{3, 4}; !reflect.DeepEqual(got.union, want) {
		t.Fatalf("admission union = %v, want %v", got.union, want)
	}
	if got.summary.MinItems != 1 || got.summary.MaxItems != 1 || got.summary.Epochs != 2 {
		t.Fatalf("summary counts = %+v", got.summary)
	}

	findAudit := func(at, id int64) AdmissionAuditRow {
		t.Helper()
		for _, row := range got.audit {
			if row.Epoch == at && row.ItemID == id {
				return row
			}
		}
		t.Fatalf("missing audit epoch=%d item=%d", at, id)
		return AdmissionAuditRow{}
	}
	thin := findAudit(epoch, 1)
	if thin.HistoryHours != 23 || thin.PrefilterPath != "1h" || thin.PassingHours != 1 || thin.Denominator != 1 {
		t.Fatalf("passing thin-history audit = %+v", thin)
	}
	if thin.TopNRank != 2 || thin.Admitted {
		t.Fatalf("post-Max/pre-topN audit rank = %+v, want rank 2 and not admitted", thin)
	}
	missing := findAudit(epoch, 2)
	if missing.HistoryHours != 23 || missing.PrefilterPath != "1h" || missing.PassingHours != 0 || missing.Denominator != 0 || missing.Admitted {
		t.Fatalf("missing fallback audit = %+v", missing)
	}
	boundary := findAudit(epoch, 3)
	if boundary.HistoryHours != 0 || boundary.Admitted {
		t.Fatalf("boundary row leaked into epoch h: %+v", boundary)
	}
	boundaryNext := findAudit(epoch+bucketSeconds1h, 3)
	if boundaryNext.HistoryHours != 1 || boundaryNext.PrefilterPath != "1h" || !boundaryNext.Admitted {
		t.Fatalf("boundary row did not enter at h+1: %+v", boundaryNext)
	}
}

func TestAdmissionWarmupUsesCompleteClockHours(t *testing.T) {
	firstTS := int64(100*3600 + 300) // collection began five minutes into an hour
	lastTS := firstTS + 200*3600
	cfg := spanCfg(2, 2)
	minimum := ceilToHour(firstTS) + int64(evaluate.PrefilterWindowHours*3600)
	if evalStart := firstTS + int64(evaluate.LookbackHours*3600); evalStart > minimum {
		minimum = evalStart
	}

	grid, err := buildDecisionGrid(firstTS, lastTS, cfg, nil, nil, &minimum, true)
	if err != nil {
		t.Fatalf("buildDecisionGrid: %v", err)
	}
	if grid.CycleStarts[0] < minimum {
		t.Fatalf("first cycle %d precedes warm-up bound %d", grid.CycleStarts[0], minimum)
	}
	if floorToHour(grid.CycleStarts[0])-ceilToHour(firstTS) < int64(evaluate.PrefilterWindowHours*3600) {
		t.Fatalf("first cycle does not have 168 complete clock hours: first=%d cycle=%d", firstTS, grid.CycleStarts[0])
	}

	tooEarly := minimum - 1
	_, err = buildDecisionGrid(firstTS, lastTS, cfg, &tooEarly, nil, &minimum, true)
	if err == nil {
		t.Fatal("requested start before admission warm-up was accepted")
	}
	firstValid := grid.CycleStarts[0]
	if !strings.Contains(err.Error(), "--start-ts") || !strings.Contains(err.Error(), "first valid timestamp is "+intString(firstValid)) {
		t.Fatalf("warm-up refusal did not name first valid timestamp %d: %v", firstValid, err)
	}
	atBound := minimum
	if _, err := buildDecisionGrid(firstTS, lastTS, cfg, &atBound, nil, &minimum, true); err != nil {
		t.Fatalf("start at warm-up bound must be accepted and advance to the next grid point: %v", err)
	}
}

func intString(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestTwoArmsCarryIdenticalAdmissionIdentity(t *testing.T) {
	const first = int64(900 * 3600)
	last := first + 2*bucketSeconds1h
	scheduleA := map[int64][]int64{first: {1, 2}, first + bucketSeconds1h: {}, last: {2}}
	scheduleB := map[int64][]int64{last: {2}, first: {1, 2}}
	epochs := hourlyEpochs(first, last)
	summaryA := AdmissionSummary{FirstEpoch: first, LastEpoch: last, Epochs: 3, MinItems: 0, MaxItems: 2, SHA256: scheduleSHA256(epochs, scheduleA)}
	summaryB := AdmissionSummary{FirstEpoch: first, LastEpoch: last, Epochs: 3, MinItems: 0, MaxItems: 2, SHA256: scheduleSHA256(epochs, scheduleB)}
	short, err := replayOnGrid(nil, spanCfg(0.5, 0.5), decisionGrid{CycleStarts: []int64{first, first + 1800, first + 3600, first + 5400, last}, LastStart: last}, false, "", evaluate.Experiment{}, true, scheduleA, floorToHour, 2, &dbEvidence{admission: &summaryA})
	if err != nil {
		t.Fatalf("short arm: %v", err)
	}
	long, err := replayOnGrid(nil, spanCfg(2, 2), decisionGrid{CycleStarts: []int64{first, last}, LastStart: last}, false, "", evaluate.Experiment{}, true, scheduleB, floorToHour, 2, &dbEvidence{admission: &summaryB})
	if err != nil {
		t.Fatalf("long arm: %v", err)
	}
	if *short.Admission != *long.Admission {
		t.Fatalf("admission identities differ: short=%+v long=%+v", short.Admission, long.Admission)
	}
	if short.UniverseSize != long.UniverseSize || short.UniverseSize != 2 {
		t.Fatalf("union sizes differ: short=%d long=%d", short.UniverseSize, long.UniverseSize)
	}
	if short.Cycles != 5 || long.Cycles != 2 || short.Total != 0 || long.Total != 0 {
		t.Fatalf("empty admitted-series cycles must still exist with zero P&L: short=%+v long=%+v", short, long)
	}
}

func TestRunDBPrefilterTwoPinnedArmsBuildIdenticalAdmission(t *testing.T) {
	st, path := newTestStore(t)
	const first = int64(1500 * 3600)
	for hour := int64(0); hour <= 174; hour++ {
		seedAdmissionRow(t, st, first+hour*bucketSeconds1h, 1, 200, 100, 500)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"historical","limit":1000,"members":false}]`))
	}))
	defer server.Close()
	t.Setenv("FLIP_API_BASE", server.URL)

	shortCfg := config.Default()
	shortCfg.DBPath = path
	shortCfg.CacheDir = t.TempDir()
	shortCfg.HorizonHours = 1
	shortCfg.SellWindowHours = 1
	longCfg := shortCfg
	longCfg.HorizonHours = 2
	longCfg.SellWindowHours = 2

	startTS := first + 168*bucketSeconds1h
	lastDecisionTS := first + 170*bucketSeconds1h
	endTS := first + 174*bucketSeconds1h
	opts := Options{
		Source: SourceDB, Universe: UniversePrefilter, TopN: 75, RankByScore: true,
		StartTS: &startTS, EndTS: &endTS, LastDecisionTS: &lastDecisionTS,
	}
	short, err := Run(context.Background(), &shortCfg, opts)
	if err != nil {
		t.Fatalf("short arm: %v", err)
	}
	long, err := Run(context.Background(), &longCfg, opts)
	if err != nil {
		t.Fatalf("long arm: %v", err)
	}
	if short.Admission == nil || long.Admission == nil {
		t.Fatalf("admission metadata missing: short=%+v long=%+v", short.Admission, long.Admission)
	}
	if !reflect.DeepEqual(*short.Admission, *long.Admission) {
		t.Fatalf("pinned arms built different admission schedules: short=%+v long=%+v", *short.Admission, *long.Admission)
	}
	// Prefilter mode reports the identity under BOTH names, so a sweep can
	// assert UniverseSHA256 without asking which universe mode ran.
	if short.UniverseSHA256 == nil || long.UniverseSHA256 == nil {
		t.Fatalf("universe hash missing: short=%v long=%v", short.UniverseSHA256, long.UniverseSHA256)
	}
	if *short.UniverseSHA256 != *long.UniverseSHA256 {
		t.Fatalf("pinned arms reported different universe hashes: short=%s long=%s", *short.UniverseSHA256, *long.UniverseSHA256)
	}
	if *short.UniverseSHA256 != short.Admission.SHA256 {
		t.Fatalf("universe hash %s is not the admission schedule hash %s", *short.UniverseSHA256, short.Admission.SHA256)
	}
	if short.UniverseSize != long.UniverseSize || short.UniverseSize != 1 {
		t.Fatalf("pinned arms built different unions: short=%d long=%d", short.UniverseSize, long.UniverseSize)
	}
	for name, res := range map[string]*Result{"short": short, "long": long} {
		if res.StartTS != startTS || res.LastDecisionTS != lastDecisionTS {
			t.Errorf("%s arm did not preserve pinned period: start=%d last=%d", name, res.StartTS, res.LastDecisionTS)
		}
		gap := lastDecisionTS - res.EndTS
		if gap < 0 || float64(gap) >= res.StepHours*3600 {
			t.Errorf("%s arm right edge violates landing rule: end=%d cap=%d step=%.1fh", name, res.EndTS, lastDecisionTS, res.StepHours)
		}
	}
	if short.Cycles != 3 || long.Cycles != 2 {
		t.Fatalf("pinned grids have wrong cycle counts: short=%d long=%d", short.Cycles, long.Cycles)
	}
}

func TestCandidateItemsForCycleUsesScheduleOrder(t *testing.T) {
	const epoch = int64(1200 * 3600)
	items := []itemSeries{
		{Meta: evaluate.ItemMeta{ID: 1}},
		{Meta: evaluate.ItemMeta{ID: 2}},
		{Meta: evaluate.ItemMeta{ID: 3}},
	}
	static := []*itemSeries{&items[0], &items[1], &items[2]}
	byID := map[int64]*itemSeries{1: &items[0], 2: &items[1], 3: &items[2]}
	if got := candidateItemsForCycle(static, byID, nil, floorToHour, epoch+300); !reflect.DeepEqual(got, static) {
		t.Fatalf("nil schedule changed compatibility order: %v", got)
	}
	schedule := map[int64][]int64{epoch: {3, 99, 1}, epoch + bucketSeconds1h: {2}}
	got := candidateItemsForCycle(static, byID, schedule, floorToHour, epoch+1800)
	if len(got) != 2 || got[0].Meta.ID != 3 || got[1].Meta.ID != 1 {
		gotIDs := make([]int64, len(got))
		for i, item := range got {
			gotIDs[i] = item.Meta.ID
		}
		t.Fatalf("dynamic candidates = %v, want schedule order [3,1] with missing union ID skipped", gotIDs)
	}
	if got := candidateItemsForCycle(static, byID, schedule, floorToHour, epoch+2*bucketSeconds1h); len(got) != 0 {
		t.Fatalf("missing/empty schedule epoch produced %d candidates", len(got))
	}
}

func TestRunRejectsInvalidUniverseCombinations(t *testing.T) {
	cfg := config.Default()
	tests := []struct {
		name string
		opts Options
		want string
	}{
		{name: "unknown mode", opts: Options{Universe: UniverseMode(99)}, want: "unknown universe"},
		{name: "prefilter api", opts: Options{Source: SourceAPI, Universe: UniversePrefilter}, want: "requires source db"},
		{name: "prefilter item ids", opts: Options{Source: SourceDB, Universe: UniversePrefilter, ItemIDs: []int64{1}}, want: "cannot be combined"},
		{name: "exclude without source db", opts: Options{Source: SourceAPI, ExcludeItemIDs: []int64{1}, TopN: 5}, want: "excluding items requires source db"},
		{name: "exclude with item ids", opts: Options{Source: SourceDB, ExcludeItemIDs: []int64{1}, ItemIDs: []int64{2}}, want: "not explicit item IDs"},
		{name: "audit compatibility", opts: Options{Source: SourceDB, AdmissionAuditIDs: []int64{1}}, want: "admission audit requires"},
		{name: "zero top N", opts: Options{Source: SourceDB, TopN: 0}, want: "greater than zero"},
		{name: "negative top N", opts: Options{Source: SourceDB, TopN: -1}, want: "greater than zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Run(context.Background(), &cfg, tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestRunExplicitItemIDsIgnoreTopN(t *testing.T) {
	cfg := config.Default()
	cfg.DBPath = filepath.Join(t.TempDir(), "market.db")
	cfg.CacheDir = t.TempDir()
	_, err := Run(context.Background(), &cfg, Options{ItemIDs: []int64{1}, TopN: 0})
	if err == nil {
		t.Fatal("empty DB unexpectedly produced a replay")
	}
	if strings.Contains(err.Error(), "top N") || !strings.Contains(err.Error(), "No collected data") {
		t.Fatalf("explicit item IDs did not bypass TopN validation: %v", err)
	}
}

func TestRunDBPrefilterBuildsAdmissionBeforeLoadingUnionSeries(t *testing.T) {
	st, path := newTestStore(t)
	const first = int64(1000 * 3600)
	for hour := int64(0); hour <= 171; hour++ {
		seedAdmissionRow(t, st, first+hour*bucketSeconds1h, 1, 200, 100, 500)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"historical","limit":1000,"members":false}]`))
	}))
	defer server.Close()
	t.Setenv("FLIP_API_BASE", server.URL)

	cfg := config.Default()
	cfg.DBPath = path
	cfg.CacheDir = t.TempDir()
	cfg.HorizonHours = 1
	cfg.SellWindowHours = 1
	res, err := Run(context.Background(), &cfg, Options{
		Source: SourceDB, Universe: UniversePrefilter, TopN: 75, RankByScore: true,
		AdmissionAuditIDs: []int64{1},
	})
	if err != nil {
		t.Fatalf("Run historical prefilter: %v", err)
	}
	if res.Admission == nil {
		t.Fatal("historical-prefilter result omitted admission summary")
	}
	if res.StartTS != first+168*bucketSeconds1h {
		t.Fatalf("first cycle = %d, want first+168 complete hours = %d", res.StartTS, first+168*bucketSeconds1h)
	}
	if res.Admission.FirstEpoch != res.StartTS || res.Admission.LastEpoch != first+169*bucketSeconds1h {
		t.Fatalf("schedule bounds = %+v", res.Admission)
	}
	if res.UniverseSize != 1 || res.Admission.MinItems != 1 || res.Admission.MaxItems != 1 {
		t.Fatalf("union/count metadata = universe %d admission %+v", res.UniverseSize, res.Admission)
	}
	if len(res.AdmissionAudit) != res.Admission.Epochs {
		t.Fatalf("audit rows = %d, want one per epoch (%d)", len(res.AdmissionAudit), res.Admission.Epochs)
	}
	if res.Note != dbPrefilterNote {
		t.Fatalf("prefilter note = %q", res.Note)
	}
}

func TestRunDBPrefilterResolvesEndToCollectedTimestamp(t *testing.T) {
	st, path := newTestStore(t)
	const first = int64(2000 * 3600)
	for hour := int64(0); hour <= 170; hour++ {
		seedAdmissionRow(t, st, first+hour*bucketSeconds1h, 1, 200, 100, 500)
	}
	// A later row makes the DB's global right edge exceed --end-ts, while
	// hour 171 remains uncollected. The explicit bound falls in that gap.
	seedAdmissionRow(t, st, first+172*bucketSeconds1h, 1, 200, 100, 500)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"historical","limit":1000,"members":false}]`))
	}))
	defer server.Close()
	t.Setenv("FLIP_API_BASE", server.URL)

	cfg := config.Default()
	cfg.DBPath = path
	cfg.CacheDir = t.TempDir()
	cfg.HorizonHours = 1
	cfg.SellWindowHours = 1
	endTS := first + 171*bucketSeconds1h + bucketSeconds1h/2
	res, err := Run(context.Background(), &cfg, Options{
		Source: SourceDB, Universe: UniversePrefilter, TopN: 75, RankByScore: true,
		EndTS: &endTS,
	})
	if err != nil {
		t.Fatalf("Run historical prefilter: %v", err)
	}
	// The latest actual row at or before the bound is hour 170. Reserving a
	// 1h buy window plus 1h sell window leaves hour 168 as the final decision.
	wantDecision := first + 168*bucketSeconds1h
	if res.LastDecisionTS != wantDecision || res.EndTS != wantDecision || res.Cycles != 1 {
		t.Fatalf("decision grid used requested bound instead of collected right edge: last=%d end=%d cycles=%d, want %d/%d/1",
			res.LastDecisionTS, res.EndTS, res.Cycles, wantDecision, wantDecision)
	}
	if res.Admission == nil || res.Admission.FirstEpoch != wantDecision || res.Admission.LastEpoch != wantDecision {
		t.Fatalf("schedule bounds did not use resolved decision span: %+v", res.Admission)
	}

	beforeFirst := first - 1
	_, err = Run(context.Background(), &cfg, Options{
		Source: SourceDB, Universe: UniversePrefilter, TopN: 75, EndTS: &beforeFirst,
	})
	if err == nil || !strings.Contains(err.Error(), "at or before --end-ts") {
		t.Fatalf("end bound before all collected data: error = %v", err)
	}
}

// legacyJSONResult mirrors Result immediately before admission metadata was
// added, plus the fields every report has gained since: the clock, which a
// legacy-grid replay must name so its output cannot pass for a controlled
// comparison (#532); the revisit policy, which must label zero delay as the
// sensitivity case (#534); and the economic result contract, which replaced
// slot_hours and gp_per_slot_h (#537). Marshaling through it proves nil optional fields leave
// compatibility mode otherwise byte-for-byte unchanged, including field
// order and nil slices.
type legacyJSONResult struct {
	StartTS        int64   `json:"start_ts"`
	EndTS          int64   `json:"end_ts"`
	StepHours      float64 `json:"step_hours"`
	LastDecisionTS int64   `json:"last_decision_ts"`
	Clock          struct {
		Mode string `json:"mode"`
	} `json:"clock"`
	Revisit struct {
		Mode        string `json:"mode"`
		Sensitivity bool   `json:"sensitivity"`
	} `json:"revisit"`
	UniverseSize   int `json:"universe_size"`
	Cycles         int
	GPPerCycle     float64
	GPPerHour      float64
	ProfitableFrac float64
	Total          float64
	MaxDrawdown    float64
	Economics      Economics `json:"economics"`
	HasBuyTouch    bool
	PredBuyTouch   float64
	RealBuyTouch   float64
	HasBuyFrac     bool
	MeanBuyFrac    float64
	HasSellTouch   bool
	PredSellTouch  float64
	RealSellTouch  float64
	HasSellFrac    bool
	MeanSellFrac   float64
	MaxWindowTS    int64
	Note           string
	Trace          []TraceLine
	Items          []ItemResult
}

func TestTopVolumeResultJSONRemainsByteIdentical(t *testing.T) {
	current := Result{
		StartTS: 1, EndTS: 2, StepHours: 4, LastDecisionTS: 3, Clock: legacyClock(), Revisit: zeroDelayPolicy(), UniverseSize: 75,
		Cycles: 2, GPPerCycle: 1.5, GPPerHour: .25, ProfitableFrac: .5,
		Total: 3, MaxDrawdown: 4,
		Economics:   Economics{Version: EconomicsVersion, SoldProfitGP: 3, OccupiedSlotHours: 5, RealizedGPPerSlotHour: ptr(.6)},
		HasBuyTouch: true, PredBuyTouch: .7, RealBuyTouch: .8,
		HasBuyFrac: true, MeanBuyFrac: .9, HasSellTouch: true,
		PredSellTouch: .4, RealSellTouch: .3, HasSellFrac: true, MeanSellFrac: .2,
		MaxWindowTS: 9, Note: dbNote,
		Trace: []TraceLine{{CycleTS: 1, ItemID: 2}},
		Items: []ItemResult{{ItemID: 2, ItemName: "item"}},
	}
	got, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	var legacy legacyJSONResult
	if err := json.Unmarshal(got, &legacy); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("top-volume JSON changed\ngot:  %s\nwant: %s", got, want)
	}
	if !strings.Contains(string(got), `"clock":{"mode":"legacy-grid"}`) {
		t.Fatalf("compatibility JSON does not name the legacy clock: %s", got)
	}
	if !strings.Contains(string(got), `"revisit":{"mode":"zero-delay","sensitivity":true}`) {
		t.Fatalf("compatibility JSON does not label the zero-delay sensitivity case: %s", got)
	}
	if strings.Contains(string(got), "admission") {
		t.Fatalf("compatibility JSON contains admission metadata: %s", got)
	}
}

// admissionKey names one item's admission record at one epoch.
type admissionKey struct{ epoch, itemID int64 }

// checkAdmissionMembership reports how rows differ from want: a key without
// exactly one record, a record want does not name, or a wrong decision.
func checkAdmissionMembership(rows []AdmissionAuditRow, want map[admissionKey]bool) []string {
	seen := make(map[admissionKey]int, len(rows))
	var problems []string
	for _, row := range rows {
		k := admissionKey{row.Epoch, row.ItemID}
		seen[k]++
		admitted, ok := want[k]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("unexpected record epoch=%d item=%d", k.epoch, k.itemID))
		case seen[k] == 1 && row.Admitted != admitted:
			problems = append(problems, fmt.Sprintf("epoch=%d item=%d admitted=%v, want %v", k.epoch, k.itemID, row.Admitted, admitted))
		}
	}
	for k := range want {
		if seen[k] != 1 {
			problems = append(problems, fmt.Sprintf("epoch=%d item=%d has %d records, want 1", k.epoch, k.itemID, seen[k]))
		}
	}
	return problems
}

// TestRunDBPrefilterExcludeItemIDsRemovesItemFromAdmission: an excluded item
// is rejected by the Prefilter as though blacklisted, so exactly that item
// leaves each epoch's admitted universe and the hash changes, while the
// caller's blacklist is untouched. The market selects no trade either way, so
// only the per-item admission records can tell which item was excluded.
func TestRunDBPrefilterExcludeItemIDsRemovesItemFromAdmission(t *testing.T) {
	st, path := newTestStore(t)
	const first = int64(3000 * 3600)
	for hour := int64(0); hour <= 171; hour++ {
		seedAdmissionRow(t, st, first+hour*bucketSeconds1h, 1, 200, 100, 500)
		seedAdmissionRow(t, st, first+hour*bucketSeconds1h, 2, 200, 100, 500)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"excluded","limit":1000,"members":false},{"id":2,"name":"kept","limit":1000,"members":false}]`))
	}))
	defer server.Close()
	t.Setenv("FLIP_API_BASE", server.URL)

	cfg := config.Default()
	cfg.DBPath = path
	cfg.CacheDir = t.TempDir()
	cfg.HorizonHours = 1
	cfg.SellWindowHours = 1
	cfg.BlacklistIDs = []int64{99}
	run := func(name string, exclude []int64) *Result {
		t.Helper()
		opts := Options{Source: SourceDB, Universe: UniversePrefilter, TopN: 75, RankByScore: true,
			AdmissionAuditIDs: []int64{1, 2}, ExcludeItemIDs: exclude}
		res, err := Run(context.Background(), &cfg, opts)
		if err != nil {
			t.Fatalf("%s run: %v", name, err)
		}
		if res.Admission == nil {
			t.Fatalf("%s run: admission metadata missing", name)
		}
		if len(res.Trace) != 0 || len(res.Items) != 0 {
			t.Fatalf("%s run selected a trade (trace %+v, items %+v); the fixture must stay trade-free", name, res.Trace, res.Items)
		}
		return res
	}
	base := run("unexcluded", nil)
	res := run("excluded", []int64{1})
	neighbor := run("neighbor-excluded", []int64{2})

	// The first decision epoch is the first with a full 168-hour window.
	h168, h169 := first+168*bucketSeconds1h, first+169*bucketSeconds1h
	wantBase := map[admissionKey]bool{{h168, 1}: true, {h168, 2}: true, {h169, 1}: true, {h169, 2}: true}
	wantExcluded := map[admissionKey]bool{{h168, 1}: false, {h168, 2}: true, {h169, 1}: false, {h169, 2}: true}
	if problems := checkAdmissionMembership(base.AdmissionAudit, wantBase); len(problems) > 0 {
		t.Errorf("unexcluded admission: %v", problems)
	}
	if problems := checkAdmissionMembership(res.AdmissionAudit, wantExcluded); len(problems) > 0 {
		t.Errorf("excluded admission: %v", problems)
	}
	for _, row := range res.AdmissionAudit {
		if row.ItemID == 1 && row.StructuralReason != evaluate.CheckBlacklist {
			t.Errorf("excluded item 1 at epoch %d refused for %q, want %q", row.Epoch, row.StructuralReason, evaluate.CheckBlacklist)
		}
	}

	// The membership check itself must see an ignored exclusion, one applied
	// to the neighboring ID, and a missing or duplicated record.
	if checkAdmissionMembership(base.AdmissionAudit, wantExcluded) == nil {
		t.Error("ignoring the exclusion passed the excluded membership check")
	}
	if checkAdmissionMembership(neighbor.AdmissionAudit, wantExcluded) == nil {
		t.Error("excluding neighboring item 2 passed the excluded membership check")
	}
	if len(res.AdmissionAudit) > 0 {
		if checkAdmissionMembership(res.AdmissionAudit[1:], wantExcluded) == nil {
			t.Error("a missing admission record passed the membership check")
		}
		duplicated := append(slices.Clone(res.AdmissionAudit), res.AdmissionAudit[0])
		if checkAdmissionMembership(duplicated, wantExcluded) == nil {
			t.Error("a duplicated admission record passed the membership check")
		}
	}

	if base.Admission.SHA256 == res.Admission.SHA256 {
		t.Errorf("admission hash did not change when item 1 was excluded: %s", res.Admission.SHA256)
	}
	if !reflect.DeepEqual(cfg.BlacklistIDs, []int64{99}) {
		t.Errorf("caller's BlacklistIDs mutated: %v", cfg.BlacklistIDs)
	}
}
