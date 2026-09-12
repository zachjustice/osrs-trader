package backtest

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/store"
)

// newTestStore opens a fresh market.db under t.TempDir().
func newTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return st, path
}

func testCfg(t *testing.T, dbPath string) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DBPath = dbPath
	cfg.CacheDir = t.TempDir()
	return &cfg
}

// TestRunDBNoCollectedData: an empty (freshly created) market.db must bail
// out with the "No collected data" message rather than an error -- see the
// InsufficientDataError doc comment for why this is a *InsufficientDataError,
// not a generic error.
func TestRunDBNoCollectedData(t *testing.T) {
	_, path := newTestStore(t)
	cfg := testCfg(t, path)

	_, err := runDB(context.Background(), cfg, 75, nil, false, false, false, nil, false)
	if err == nil {
		t.Fatal("expected an error for an empty market.db")
	}
	ide, ok := err.(*InsufficientDataError)
	if !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	if !strings.Contains(ide.Error(), "No collected data in") {
		t.Errorf("unexpected message: %q", ide.Error())
	}
}

// TestRunDBCoverageTooShort: seeding far less than
// LookbackHours+horizon+sell_window of span must produce the "DB coverage
// too short" message -- the same boundary e2e/cli_backtest_test.go
// pins at the CLI layer (TestBacktestDBCoverageTooShort), exercised here
// directly against this package's own runDB.
func TestRunDBCoverageTooShort(t *testing.T) {
	st, path := newTestStore(t)
	base := int64(1_700_000_000)
	for i := int64(0); i < 5; i++ {
		ts := base + i*300
		high, low := int64(100), int64(90)
		if _, err := st.InsertWindow(ts, map[int64]store.Row{
			561: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 100, LowPriceVolume: 100},
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	st.Close()

	cfg := testCfg(t, path)
	_, err := runDB(context.Background(), cfg, 75, nil, false, false, false, nil, false)
	if err == nil {
		t.Fatal("expected an error for a too-short DB span")
	}
	ide, ok := err.(*InsufficientDataError)
	if !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	if !strings.Contains(ide.Error(), "DB coverage too short") {
		t.Errorf("unexpected message: %q", ide.Error())
	}
}

// TestBuildTopVolumeScheduleExcludesFutureVolume pins the fix in
// plans/done/2026_08_30-test-backtest-no-lookahead.md: an early epoch's
// top-volume schedule must not change when a bucket timestamped after that
// epoch is later appended to the store, and a later epoch whose own
// trailing lookback window reaches that bucket must rank it in.
//
// The keying moved from the exact cycle start to the hourly epoch
// (plans/done/2026_09_09-sweep-top-volume-identity.md), so these timestamps are
// hour-aligned and the exclusive right edge is now [lo, epoch-1]. The
// property being asserted is unchanged.
//
// Item 1 gets the larger volume at firstTS, so it ranks first for an early
// epoch whose lookback window is [firstTS, earlyEpoch-1]. Item 2 then gets a
// much larger bucket strictly after earlyEpoch: recomputing the early
// epoch's schedule must return the identical, item-1-first order (no
// lookahead), while a later epoch whose window reaches the new bucket must
// rank item 2 first (the same data, once it is actually historical, is
// admitted).
func TestBuildTopVolumeScheduleExcludesFutureVolume(t *testing.T) {
	st, _ := newTestStore(t)
	firstTS := int64(472_222 * bucketSeconds1h) // hour-aligned, so epochs land on seeded buckets
	high, low := int64(100), int64(90)

	if _, err := st.InsertWindow(firstTS, map[int64]store.Row{
		1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 5000, LowPriceVolume: 5000},
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 10, LowPriceVolume: 10},
	}); err != nil {
		t.Fatalf("seed prior volume: %v", err)
	}

	earlyEpoch := firstTS + bucketSeconds1h // lookback window: [firstTS, earlyEpoch-1]
	before, _, _, err := buildTopVolumeSchedule(st, earlyEpoch, earlyEpoch, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (before): %v", err)
	}
	wantEarly := []int64{1, 2}
	if !reflect.DeepEqual(before[earlyEpoch], wantEarly) {
		t.Fatalf("early epoch before append: got %v, want %v", before[earlyEpoch], wantEarly)
	}

	// A very large item-2 bucket strictly after earlyEpoch, stamped on the
	// following epoch so the exclusive right edge can be pinned below.
	futureTS := earlyEpoch + bucketSeconds1h
	if _, err := st.InsertWindow(futureTS, map[int64]store.Row{
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 1_000_000, LowPriceVolume: 1_000_000},
	}); err != nil {
		t.Fatalf("seed future volume: %v", err)
	}

	after, _, _, err := buildTopVolumeSchedule(st, earlyEpoch, earlyEpoch, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (after): %v", err)
	}
	if !reflect.DeepEqual(after[earlyEpoch], before[earlyEpoch]) {
		t.Fatalf("appending future volume changed the early epoch's schedule: before %v, after %v",
			before[earlyEpoch], after[earlyEpoch])
	}

	// The window ends at epoch-1, not epoch: a bucket stamped at the decision
	// instant itself is not prior evidence. The epoch that lands exactly on
	// the huge item-2 bucket must still rank item 1 first -- an inclusive
	// [lo, epoch] window would flip this to {2, 1}.
	onTheInstant, _, _, err := buildTopVolumeSchedule(st, futureTS, futureTS, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (on the instant): %v", err)
	}
	if !reflect.DeepEqual(onTheInstant[futureTS], wantEarly) {
		t.Fatalf("epoch %d counted its own bucket as prior evidence: got %v, want %v",
			futureTS, onTheInstant[futureTS], wantEarly)
	}

	// A later epoch whose lookback window reaches futureTS must rank item 2
	// first, now that the bucket is actually historical.
	lateEpoch := futureTS + bucketSeconds1h
	late, _, _, err := buildTopVolumeSchedule(st, lateEpoch, lateEpoch, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (late): %v", err)
	}
	wantLate := []int64{2, 1}
	if !reflect.DeepEqual(late[lateEpoch], wantLate) {
		t.Fatalf("late epoch: got %v, want %v (item 2's now-historical volume should rank first)", late[lateEpoch], wantLate)
	}
}

// topItemsByVolumeSQL is the per-epoch GROUP BY that buildTopVolumeSchedule
// used to issue once per hourly epoch, kept here verbatim as the oracle the
// sliding window is graded against. It deliberately does NOT go through
// internal/store: the point is to compare the new code with the old query
// itself, and SQLite is the authority on what that query returned -- ties,
// zero-volume buckets, an empty range and the LIMIT all included.
func topItemsByVolumeSQL(t *testing.T, db *sql.DB, startTS, endTS int64, n int) []int64 {
	t.Helper()
	rows, err := db.Query(
		`SELECT item_id, SUM(high_price_volume + low_price_volume) AS vol
		 FROM five_minute
		 WHERE ts BETWEEN ? AND ?
		 GROUP BY item_id
		 ORDER BY vol DESC, item_id ASC
		 LIMIT ?`,
		startTS, endTS, n,
	)
	if err != nil {
		t.Fatalf("reference query: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var itemID, vol int64
		if err := rows.Scan(&itemID, &vol); err != nil {
			t.Fatalf("reference scan: %v", err)
		}
		out = append(out, itemID)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reference rows: %v", err)
	}
	return out
}

// TestTopVolumeScheduleMatchesPerEpochSQL pins the one thing commit 3 of
// plans/done/2026_09_09-sweep-top-volume-identity.md is allowed to be: a strict
// no-op. buildTopVolumeSchedule now slides one ascending scan across the
// epochs instead of running a GROUP BY per epoch, and the schedule, the
// union and the identity hash must all be indistinguishable from what the
// replaced query produced.
//
// The seed is built to exercise the places the two implementations could
// diverge rather than a generic span:
//
//   - The first epochs' lookback windows reach back before firstTS and are
//     clamped by it, so the scan's left edge has to be the clamped one.
//   - The span outlives the 24h lookback, so buckets really do fall out of
//     the window and the running per-item totals have to be decremented.
//   - Items 3 and 4 carry identical volume in every bucket, so every epoch
//     hits the vol-DESC tie and must break it on ascending item ID.
//   - Item 5 trades only in the first hour and every one of its buckets is
//     zero-volume: it is PRESENT in an early window (a GROUP BY returns it,
//     summing to zero) and gone from a later one, which a volume-only
//     accumulator would get wrong in both directions.
//   - Item 6 trades in exactly ONE hour-aligned bucket, with enough volume to
//     rank first whenever that bucket is in the window and to vanish from the
//     cut when it is not. It makes both window edges VISIBLE in the ranking:
//     the epoch it lands on must not count it (exclusive right edge) and the
//     epoch whose clamped left edge falls exactly on it must still count it.
//     Without it the comparison is blind to an off-by-one at either edge --
//     a one-bucket shift only perturbs the sums, and equal perturbations of a
//     smooth seed leave the ORDER, which is all a schedule records, unchanged.
//
// It runs at two top-N values because they test different halves: 3 cuts the
// tie pair and pins the ordering, while 10 admits every item and pins the
// zero-volume presence the cut would otherwise hide.
func TestTopVolumeScheduleMatchesPerEpochSQL(t *testing.T) {
	st, path := newTestStore(t)
	firstTS := int64(1700 * bucketSeconds1h)
	const spanHours = 30
	high, low := int64(100), int64(90)
	// Hour-aligned, so it can land exactly on an epoch (the right edge) and
	// exactly on another epoch's lookback start (the left edge).
	spikeTS := firstTS + 5*bucketSeconds1h

	for i := int64(0); i*300 <= spanHours*bucketSeconds1h; i++ {
		ts := firstTS + i*300
		rows := map[int64]store.Row{
			1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 5000 - 8*i, LowPriceVolume: 5000 - 8*i},
			2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 100 + 12*i, LowPriceVolume: 100 + 12*i},
			3: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 300, LowPriceVolume: 300},
			4: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 300, LowPriceVolume: 300},
		}
		if ts < firstTS+bucketSeconds1h {
			rows[5] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 0, LowPriceVolume: 0}
		}
		if ts == spikeTS {
			rows[6] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 9_000_000, LowPriceVolume: 9_000_000}
		}
		if _, err := st.InsertWindow(ts, rows); err != nil {
			t.Fatalf("seed %d: %v", ts, err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open reference connection: %v", err)
	}
	defer db.Close()

	firstEpoch := firstTS + 2*bucketSeconds1h // window clamped by firstTS
	lastEpoch := firstTS + spanHours*bucketSeconds1h
	lookbackS := int64(evaluate.LookbackHours * 3600)

	for _, topN := range []int{3, 10} {
		schedule, union, epochs, err := buildTopVolumeSchedule(st, firstEpoch, lastEpoch, firstTS, topN)
		if err != nil {
			t.Fatalf("buildTopVolumeSchedule (top-n %d): %v", topN, err)
		}

		want := make(map[int64][]int64, len(epochs))
		unionSet := map[int64]struct{}{}
		for _, epoch := range epochs {
			lo := epoch - lookbackS
			if lo < firstTS {
				lo = firstTS
			}
			ids := topItemsByVolumeSQL(t, db, lo, epoch-1, topN)
			want[epoch] = ids
			for _, id := range ids {
				unionSet[id] = struct{}{}
			}
		}
		wantUnion := make([]int64, 0, len(unionSet))
		for id := range unionSet {
			wantUnion = append(wantUnion, id)
		}
		sort.Slice(wantUnion, func(i, j int) bool { return wantUnion[i] < wantUnion[j] })

		if !reflect.DeepEqual(schedule, want) {
			for _, epoch := range epochs {
				if !reflect.DeepEqual(schedule[epoch], want[epoch]) {
					t.Fatalf("top-n %d, epoch %d: sliding window built %v, per-epoch SQL built %v",
						topN, epoch, schedule[epoch], want[epoch])
				}
			}
			t.Fatalf("top-n %d: schedules differ in their epoch keys: %v vs %v", topN, schedule, want)
		}
		if !reflect.DeepEqual(union, wantUnion) {
			t.Fatalf("top-n %d: union %v, want %v", topN, union, wantUnion)
		}
		if got, w := scheduleSHA256(epochs, schedule), scheduleSHA256(epochs, want); got != w {
			t.Fatalf("top-n %d: universe hash %s, want %s", topN, got, w)
		}

		// The comparison is only worth anything if the seed actually reaches
		// the divergences it was built for: a tie the cut has to order, a
		// window clamped by firstTS, and a zero-volume item that is present
		// early and gone late.
		if topN == 3 {
			// Items 3 and 4 carry the same volume, so the cut has to split
			// them, and only the ascending-item-ID tie-break decides which
			// side of it each lands on.
			if got := schedule[lastEpoch]; !reflect.DeepEqual(got, []int64{1, 2, 3}) {
				t.Fatalf("tie between items 3 and 4 is not being split by the cut: last epoch = %v", got)
			}
			// Item 6's single bucket makes both window edges visible in the
			// ranking, so the comparison above is measuring them.
			if containsID(schedule[spikeTS], 6) {
				t.Fatalf("epoch %d counted its own bucket as prior evidence: %v", spikeTS, schedule[spikeTS])
			}
			if got := schedule[spikeTS+bucketSeconds1h]; len(got) == 0 || got[0] != 6 {
				t.Fatalf("epoch %d should rank the spike first, got %v", spikeTS+bucketSeconds1h, got)
			}
			lastCovering := spikeTS + lookbackS // lookback start lands exactly on the spike
			if !containsID(schedule[lastCovering], 6) {
				t.Fatalf("epoch %d dropped a bucket sitting exactly on its lookback start: %v",
					lastCovering, schedule[lastCovering])
			}
			if containsID(schedule[lastCovering+bucketSeconds1h], 6) {
				t.Fatalf("epoch %d still counts a spike that has aged out: %v",
					lastCovering+bucketSeconds1h, schedule[lastCovering+bucketSeconds1h])
			}
		}
		if topN == 10 {
			if got := schedule[lastEpoch]; !reflect.DeepEqual(got, []int64{1, 2, 3, 4}) {
				t.Fatalf("uncut last epoch = %v, want the tie ordered 3 before 4 behind items 1 and 2", got)
			}
			if !containsID(schedule[firstEpoch], 5) {
				t.Fatalf("zero-volume item 5 missing from the clamped early window %v", schedule[firstEpoch])
			}
			if containsID(schedule[lastEpoch], 5) {
				t.Fatalf("item 5 should have aged out of the last epoch's window: %v", schedule[lastEpoch])
			}
		}
	}
}

func containsID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestTopVolumeScheduleIsIndependentOfHorizon is the invariant a horizon
// sweep's comparability check rests on: over one pinned span, every arm must
// be OFFERED the same items, whatever cfg.HorizonHours is. Keyed on the exact
// cycle start, six arms over the sweep's own span produced three different
// universes (plans/done/2026_09_09-sweep-top-volume-identity.md); keyed on the
// hourly epoch they produce one.
//
// It walks the same three steps runDBWithStart does -- buildDecisionGrid,
// scheduleEpochRange, buildTopVolumeSchedule -- because that composition is
// where the horizon could leak in: the grid legitimately differs between the
// arms (0.25h steps vs 3h steps), and the schedule derived from it must not.
func TestTopVolumeScheduleIsIndependentOfHorizon(t *testing.T) {
	st, _ := newTestStore(t)
	firstTS := int64(1500 * bucketSeconds1h)
	lastTS := firstTS + 60*bucketSeconds1h
	high, low := int64(100), int64(90)

	// Three items whose volume ranking turns over mid-span, so a schedule
	// that sampled different hours would visibly disagree rather than
	// trivially matching on a constant ranking.
	for i := int64(0); i*300 <= lastTS-firstTS; i++ {
		ts := firstTS + i*300
		vol := func(base, slope int64) int64 { return base + slope*i }
		if _, err := st.InsertWindow(ts, map[int64]store.Row{
			1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol(5000, -5), LowPriceVolume: vol(5000, -5)},
			2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol(100, 10), LowPriceVolume: vol(100, 10)},
			3: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol(300, 0), LowPriceVolume: vol(300, 0)},
		}); err != nil {
			t.Fatalf("seed %d: %v", ts, err)
		}
	}

	startTS := firstTS + 30*bucketSeconds1h
	lastDecisionTS := firstTS + 50*bucketSeconds1h

	scheduleFor := func(horizon, sellWindow float64) map[int64][]int64 {
		t.Helper()
		cfg := config.Default()
		cfg.HorizonHours = horizon
		cfg.SellWindowHours = sellWindow
		grid, err := buildDecisionGrid(firstTS, lastTS, &cfg, &startTS, &lastDecisionTS, nil, false)
		if err != nil {
			t.Fatalf("buildDecisionGrid (h=%.2f): %v", horizon, err)
		}
		firstEpoch, lastEpoch := scheduleEpochRange(grid, &startTS, &lastDecisionTS)
		schedule, _, _, err := buildTopVolumeSchedule(st, firstEpoch, lastEpoch, firstTS, 2)
		if err != nil {
			t.Fatalf("buildTopVolumeSchedule (h=%.2f): %v", horizon, err)
		}
		return schedule
	}

	fine := scheduleFor(0.25, 0.25)
	coarse := scheduleFor(3, 3)
	if !reflect.DeepEqual(fine, coarse) {
		t.Fatalf("horizon changed the candidate universe: h=0.25 built %v, h=3 built %v", fine, coarse)
	}
	if len(fine) != 21 {
		t.Fatalf("schedule spans %d epochs, want the 21 hourly epochs in [%d, %d]", len(fine), startTS, lastDecisionTS)
	}

	// The seeded ranking really does turn over inside the pinned span, so the
	// equality above is a shared schedule and not a constant one.
	if reflect.DeepEqual(fine[startTS], fine[lastDecisionTS]) {
		t.Fatalf("ranking never turned over: both ends are %v, so the test cannot see a divergence", fine[startTS])
	}
}

// TestTopVolumeUniverseSHA256TracksScheduleOrder is the other half of the
// sweep's comparability proof: Result.UniverseSize counts the union, so it is
// blind to two arms being offered the SAME items in a different per-epoch
// order, which is exactly the difference a horizon-keyed schedule produced.
// Result.UniverseSHA256 is not blind to it.
//
// The reordering is produced by appending a real bucket that flips the volume
// ranking, not by editing a schedule by hand, so the hash is shown to track
// what the store actually says.
func TestTopVolumeUniverseSHA256TracksScheduleOrder(t *testing.T) {
	st, _ := newTestStore(t)
	firstTS := int64(472_400 * bucketSeconds1h)
	high, low := int64(100), int64(90)

	if _, err := st.InsertWindow(firstTS, map[int64]store.Row{
		1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 5000, LowPriceVolume: 5000},
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 4000, LowPriceVolume: 4000},
	}); err != nil {
		t.Fatalf("seed prior volume: %v", err)
	}

	firstEpoch := firstTS + bucketSeconds1h
	lastEpoch := firstTS + 3*bucketSeconds1h
	schedule, union, epochs, err := buildTopVolumeSchedule(st, firstEpoch, lastEpoch, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule: %v", err)
	}
	before := scheduleSHA256(epochs, schedule)
	if again := scheduleSHA256(epochs, schedule); again != before {
		t.Fatalf("repeated hash of one schedule differs: %s != %s", again, before)
	}
	wantOrder := []int64{1, 2}
	if !reflect.DeepEqual(schedule[firstEpoch], wantOrder) {
		t.Fatalf("seeded order = %v, want %v", schedule[firstEpoch], wantOrder)
	}

	// A bucket inside every epoch's lookback window that flips the ranking
	// without introducing or removing an item.
	if _, err := st.InsertWindow(firstTS+300, map[int64]store.Row{
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 9000, LowPriceVolume: 9000},
	}); err != nil {
		t.Fatalf("seed reordering volume: %v", err)
	}

	reordered, reorderedUnion, reorderedEpochs, err := buildTopVolumeSchedule(st, firstEpoch, lastEpoch, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (reordered): %v", err)
	}
	if !reflect.DeepEqual(reordered[firstEpoch], []int64{2, 1}) {
		t.Fatalf("appended bucket did not flip the ranking: got %v", reordered[firstEpoch])
	}
	if !reflect.DeepEqual(reorderedUnion, union) {
		t.Fatalf("union changed (%v -> %v); the test can no longer show the hash seeing what the size cannot",
			union, reorderedUnion)
	}
	if after := scheduleSHA256(reorderedEpochs, reordered); after == before {
		t.Fatalf("reordering an epoch's candidates left the universe hash at %s", before)
	}
}

// TestRunDBTopVolumeReportsTheScheduleItReplayed closes the loop between the
// schedule the replay actually consumed and the identity it reports: two
// pinned arms must agree on Result.UniverseSHA256, and that value must be the
// hash of the schedule buildTopVolumeSchedule produces for the same pins --
// not merely some hash both arms happen to compute the same way.
func TestRunDBTopVolumeReportsTheScheduleItReplayed(t *testing.T) {
	st, path := newTestStore(t)
	const first = int64(1600 * 3600)
	const hours = 40
	for hour := int64(0); hour <= hours; hour++ {
		ts := first + hour*bucketSeconds1h
		seedAdmissionRow(t, st, ts, 1, 200, 100, 500)
		seedAdmissionRow(t, st, ts, 2, 300, 150, 400)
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
		_, _ = w.Write([]byte(`[{"id":1,"name":"one","limit":1000,"members":false},` +
			`{"id":2,"name":"two","limit":1000,"members":false}]`))
	}))
	defer server.Close()
	t.Setenv("FLIP_API_BASE", server.URL)

	shortCfg := config.Default()
	shortCfg.DBPath = path
	shortCfg.CacheDir = t.TempDir()
	shortCfg.HorizonHours = 0.5
	shortCfg.SellWindowHours = 0.5
	longCfg := shortCfg
	longCfg.HorizonHours = 3
	longCfg.SellWindowHours = 3

	startTS := first + 26*bucketSeconds1h
	lastDecisionTS := first + 34*bucketSeconds1h
	endTS := first + hours*bucketSeconds1h
	opts := Options{
		Source: SourceDB, Universe: UniverseTopVolume, TopN: 2, RankByScore: true,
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
	if short.Admission != nil || long.Admission != nil {
		t.Fatalf("top-volume mode reported an admission schedule: short=%+v long=%+v", short.Admission, long.Admission)
	}
	if short.UniverseSHA256 == nil || long.UniverseSHA256 == nil {
		t.Fatalf("universe hash missing: short=%v long=%v", short.UniverseSHA256, long.UniverseSHA256)
	}
	if *short.UniverseSHA256 != *long.UniverseSHA256 {
		t.Fatalf("pinned arms reported different universe hashes: short=%s long=%s",
			*short.UniverseSHA256, *long.UniverseSHA256)
	}

	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	schedule, _, epochs, err := buildTopVolumeSchedule(reopened,
		floorToHour(startTS), floorToHour(lastDecisionTS), first, opts.TopN)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule: %v", err)
	}
	if want := scheduleSHA256(epochs, schedule); *short.UniverseSHA256 != want {
		t.Fatalf("reported universe hash %s is not the pinned span's schedule hash %s", *short.UniverseSHA256, want)
	}
}
