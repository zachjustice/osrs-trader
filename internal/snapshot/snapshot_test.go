package snapshot

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

const (
	freeItem       int64 = 1
	membersItem    int64 = 2
	blacklisted    int64 = 3
	thinMarginItem int64 = 4
)

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }

// measurement is one single-hour ("1h" path) Prefilter measurement that
// clears every fixed gate, with net margin set by the bid/ask pair.
func measurement(id int64, members bool, low, high float64) evaluate.PrefilterMeasurement {
	return evaluate.PrefilterMeasurement{
		ID: id, Name: fmt.Sprintf("item-%d", id), Limit: 10_000, Members: members,
		PrefilterPath: "1h",
		Hours:         []evaluate.HourMeasurement{evaluate.MeasureHour(&high, &low, 100_000)},
	}
}

// measurements spans what Personal profiles disagree about: a members item,
// an item a blacklist names, and one whose thin margin only a zero floor
// admits.
func measurements() []evaluate.PrefilterMeasurement {
	return []evaluate.PrefilterMeasurement{
		measurement(freeItem, false, 1000, 1200),
		measurement(membersItem, true, 1000, 1300),
		measurement(blacklisted, false, 1000, 1250),
		measurement(thinMarginItem, false, 10_000, 10_250),
	}
}

// evaluation is a fully populated passing Evaluation: every optional fact,
// both Fill ladders and every pointer the Quote can carry, so the
// immutability test has something to write through at every level.
func evaluation(id int64, members bool, netUnit float64) evaluate.Evaluation {
	best := &evaluate.Quote{
		Q: 0.3, Buy: 1000, Sell: 1000 + int(netUnit), NetUnit: netUnit, Qty: 500,
		PBuy:        estimators.Estimate{P: 0.9, NEff: 80},
		BuyWaitH:    f64(0.2),
		RT:          estimators.RoundTripResult{Est: estimators.Estimate{P: 0.8, NEff: 70}, HoldH: f64(0.4), NConditioning: 40},
		HorizonH:    0.25,
		SellWindowH: 0.25,
		Fill:        estimators.FillLadder{Captured: []float64{100, 300, 500, 700}},
		FillH:       f64(0.3),
		FullFlow:    2000,
		SellFill:    estimators.FillLadder{Captured: []float64{200, 400, 600}},
		SellH:       f64(0.35),
	}
	ev := evaluate.Evaluation{
		Item:            evaluate.ItemMeta{ID: id, Name: fmt.Sprintf("item-%d", id), Limit: 10_000, Members: members},
		HalfLifeH:       f64(1.5),
		OUSource:        "5m",
		DriftPerHorizon: f64(0.01),
		CoverageBid:     0.9,
		CoverageAsk:     0.95,
		Best:            best,
		LatestHigh:      i64(1100),
		LatestLow:       i64(1000),
	}
	ev.Checks = []evaluate.Check{
		{Name: "coverage", Passed: true, Detail: "ok"},
		evaluate.MinProfitCheck(*best, ev.Item.Limit, evaluate.GlobalAdmissionProfile()),
	}
	return ev
}

func evaluations() []evaluate.Evaluation {
	return []evaluate.Evaluation{
		evaluation(freeItem, false, 150),
		evaluation(membersItem, true, 250),
		evaluation(blacklisted, false, 200),
		evaluation(thinMarginItem, false, 20),
	}
}

func idsOf(evs []evaluate.Evaluation) []int64 {
	out := make([]int64, len(evs))
	for i, ev := range evs {
		out[i] = ev.Item.ID
	}
	return out
}

func containsID(evs []evaluate.Evaluation, id int64) bool {
	for _, ev := range evs {
		if ev.Item.ID == id {
			return true
		}
	}
	return false
}

func personal(t *testing.T, edit func(*config.Config)) evaluate.Profile {
	t.Helper()
	p := config.Default()
	edit(&p)
	profile := evaluate.ConfigProfile(&p)
	return profile
}

// canonical renders v deeply -- through pointers, slices, maps (in sorted
// key order) and unexported fields -- so two values with equal canonical
// forms hold equal data, whatever their addresses. It leaves out a
// Snapshot's admissions, a cache of what its measurements already hold.
func canonical(v any) string {
	var b strings.Builder
	writeCanonical(&b, reflect.ValueOf(v))
	return b.String()
}

func writeCanonical(b *strings.Builder, v reflect.Value) {
	switch v.Kind() {
	case reflect.Invalid:
		b.WriteString("<invalid>")
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		b.WriteString("&")
		writeCanonical(b, v.Elem())
	case reflect.Struct:
		b.WriteString(v.Type().String() + "{")
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).Type() == reflect.TypeFor[*admissions]() {
				continue
			}
			b.WriteString(v.Type().Field(i).Name + ":")
			writeCanonical(b, v.Field(i))
			b.WriteString(",")
		}
		b.WriteString("}")
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			b.WriteString("nil")
			return
		}
		b.WriteString("[")
		for i := 0; i < v.Len(); i++ {
			writeCanonical(b, v.Index(i))
			b.WriteString(",")
		}
		b.WriteString("]")
	case reflect.Map:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		parts := make([]string, 0, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			var kb, eb strings.Builder
			writeCanonical(&kb, iter.Key())
			writeCanonical(&eb, iter.Value())
			parts = append(parts, kb.String()+"=>"+eb.String())
		}
		sort.Strings(parts)
		b.WriteString("map[" + strings.Join(parts, ",") + "]")
	case reflect.Bool:
		fmt.Fprintf(b, "%t", v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		fmt.Fprintf(b, "%d", v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		fmt.Fprintf(b, "%d", v.Uint())
	case reflect.Float32, reflect.Float64:
		fmt.Fprintf(b, "%b", v.Float())
	case reflect.String:
		fmt.Fprintf(b, "%q", v.String())
	default:
		panic("canonical: unsupported kind " + v.Kind().String())
	}
}

func TestScoreRunsOneModelPassPerItemWithAccountFreeConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Members = false
	cfg.BlacklistIDs = []int64{blacklisted}
	cfg.MinNetMargin = 0.05
	cfg.MinProfitPerSlot = 1_000_000
	cfg.Holdings = []config.Holding{{ID: int(freeItem)}}

	in := Inputs{
		Now:          1_700_000_000.25,
		Measurements: measurements(),
		Series:       map[int64]Series{},
		Latest:       map[int64]evaluate.Latest{},
	}
	for _, m := range in.Measurements {
		if m.ID == thinMarginItem {
			continue // its history fetch failed
		}
		in.Series[m.ID] = Series{}
		in.Latest[m.ID] = evaluate.LatestMissing()
	}
	// The newest trade either side of any scored item is the market's
	// latest observation; an unscored item's is not.
	newest, older, unscored := int64(1_699_999_900), int64(1_699_999_000), int64(1_699_999_990)
	in.Latest[freeItem] = evaluate.Latest{HighTS: &older, LowTS: &newest}
	in.Latest[membersItem] = evaluate.Latest{HighTS: &older}
	in.Latest[thinMarginItem] = evaluate.Latest{HighTS: &unscored}

	calls := map[int64]int{}
	scorer := func(item evaluate.ItemMeta, _, _ series.MarketSeries, latest *evaluate.Latest, got *config.Config, now float64) evaluate.Evaluation {
		calls[item.ID]++
		if latest == nil {
			t.Errorf("item %d scored with no latest snapshot", item.ID)
		}
		if now != in.Now {
			t.Errorf("item %d scored at %v, want %v", item.ID, now, in.Now)
		}
		if got.AvailableGold != 0 || got.NSlots != 0 || !got.Members || got.BlacklistIDs != nil ||
			got.MinNetMargin != 0 || got.MinProfitPerSlot != 0 || got.Holdings != nil {
			t.Errorf("scorer handed Account-dependent configuration: %+v", got)
		}
		if got.HorizonHours != 0.5 || got.SellWindowHours != 0.5 {
			t.Errorf("scorer windows = %v/%v, want the 60-minute tier's 0.5/0.5", got.HorizonHours, got.SellWindowHours)
		}
		return evaluation(item.ID, item.Members, 100)
	}

	snap, err := Score(in, &cfg, 60, scorer)
	if err != nil {
		t.Fatalf("Score: %v", err)
	}
	want := map[int64]int{freeItem: 1, membersItem: 1, blacklisted: 1}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("model passes per item = %v, want %v", calls, want)
	}
	if snap.Tier() != 60 || snap.GeneratedAtMs() != 1_700_000_000_250 {
		t.Errorf("tier/generated = %d/%d", snap.Tier(), snap.GeneratedAtMs())
	}
	if got := snap.LatestObservedAtMs(); got != newest*1000 {
		t.Errorf("latest observation = %d, want %d", got, newest*1000)
	}
	if got := idsOf(snap.Evaluations()); !reflect.DeepEqual(got, []int64{freeItem, membersItem, blacklisted}) {
		t.Errorf("evaluated ids = %v", got)
	}
	if len(snap.Measurements()) != len(in.Measurements) {
		t.Errorf("retained %d measurements, want %d", len(snap.Measurements()), len(in.Measurements))
	}
	if _, err := Score(in, &cfg, 45, scorer); err == nil {
		t.Error("Score accepted an unconfigured tier")
	}
}

// TestGlobalAdmissionKeepsWhatPersonalProfilesExclude pins that the shared
// view is the permissive one: the members item, the blacklisted item and
// the thin-margin item are all in it, and each Personal profile narrows it
// only for itself.
func TestGlobalAdmissionKeepsWhatPersonalProfilesExclude(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())

	global := snap.ForProfile(evaluate.GlobalAdmissionProfile())
	if got := idsOf(global); len(got) != 4 {
		t.Fatalf("global admission ids = %v, want all four", got)
	}

	cfg := config.Default()
	cfg.Members = false
	cfg.BlacklistIDs = []int64{blacklisted}
	defaults := snap.ForProfile(evaluate.ConfigProfile(&cfg))
	for _, id := range []int64{membersItem, blacklisted, thinMarginItem} {
		if containsID(defaults, id) {
			t.Errorf("default profile admitted item %d", id)
		}
		if !containsID(global, id) {
			t.Errorf("global admission dropped item %d", id)
		}
	}
	if !containsID(defaults, freeItem) {
		t.Error("default profile dropped the free-to-play item")
	}

	floor := personal(t, func(p *config.Config) { p.MinProfitPerSlot = 2_147_483_647 })
	for _, ev := range snap.ForProfile(floor) {
		if ev.Rejected() == nil || *ev.Rejected() != evaluate.CheckMinProfit {
			t.Errorf("item %d under an unreachable profit floor: rejected %v", ev.Item.ID, ev.Rejected())
		}
	}
	if got := snap.Evaluations(); got[0].Rejected() != nil {
		t.Error("a personal overlay's min_profit verdict reached the shared Snapshot")
	}
}

// TestDefaultBlacklistStaysInTheSharedSnapshot pins that config.Default()'s
// blacklist filters only the profile that carries it: the Snapshot scored
// from the defaults keeps a blacklisted item, so a profile with an empty
// blacklist can still be offered it.
func TestDefaultBlacklistStaysInTheSharedSnapshot(t *testing.T) {
	cfg := config.Default()
	bond := int64(13190) // Old school bond
	if !slices.Contains(cfg.BlacklistIDs, bond) {
		t.Fatalf("config.Default() does not blacklist item %d", bond)
	}

	in := Inputs{
		Now:          1_700_000_000,
		Measurements: []evaluate.PrefilterMeasurement{measurement(bond, false, 1000, 1250)},
		Series:       map[int64]Series{bond: {}},
		Latest:       map[int64]evaluate.Latest{bond: evaluate.LatestMissing()},
	}
	// The scorer verdicts the blacklist of the configuration it is handed,
	// so a blacklist that reached the shared pass would reject the item for
	// everyone.
	scorer := func(item evaluate.ItemMeta, _, _ series.MarketSeries, _ *evaluate.Latest, got *config.Config, _ float64) evaluate.Evaluation {
		ev := evaluation(item.ID, item.Members, 200)
		ev.Checks = append(ev.Checks, evaluate.BlacklistCheck(item.ID, evaluate.ConfigProfile(got)))
		return ev
	}
	snap, err := Score(in, &cfg, cfg.DefaultTradeHorizonMinutes, scorer)
	if err != nil {
		t.Fatalf("Score: %v", err)
	}

	if got := snap.Recommend(live(evaluate.ConfigProfile(&cfg), 1_000_000_000, 8)); len(got) != 0 {
		t.Errorf("default profile was offered %v, want nothing", pickIDs(got))
	}
	empty := personal(t, func(p *config.Config) { p.BlacklistIDs = nil })
	if got := pickIDs(snap.Recommend(live(empty, 1_000_000_000, 8))); !reflect.DeepEqual(got, []int64{bond}) {
		t.Errorf("empty-blacklist profile was offered %v, want [%d]", got, bond)
	}
}

// accountWords are the substrings no field reachable from a Snapshot may
// be named with: owners, Portfolio and Offer state belong to
// an Account, and a Snapshot is shared by every Account.
var accountWords = []string{
	"user", "owner", "account", "principal", "preference", "profile", "gold", "slot",
	"blacklist", "holding", "recentbuy", "offer", "portfolio", "decision", "session",
}

// accountPackages are the packages whose types carry Account data.
var accountPackages = []string{"/internal/auth", "/internal/journal", "/internal/accounts"}

// TestForProfileReusesAdmissionsOnlyWithinAFloor asks one Snapshot for
// more margin floors than it retains, each with profiles that differ in
// everything else, in an order that revisits retained and unretained
// floors. Every answer must be the one a fresh Snapshot gives.
func TestForProfileReusesAdmissionsOnlyWithinAFloor(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())
	var profiles []evaluate.Profile
	for i := range maxRetainedAdmissions + 3 {
		margin := float64(i) / 100
		profiles = append(profiles,
			personal(t, func(p *config.Config) { p.MinNetMargin = margin }),
			personal(t, func(p *config.Config) { p.MinNetMargin = margin; p.Members = false }),
			personal(t, func(p *config.Config) {
				p.MinNetMargin = margin
				p.BlacklistIDs = []int64{blacklisted, freeItem}
			}),
		)
	}
	for round := range 2 {
		for i := range profiles {
			p := profiles[(i*7+round)%len(profiles)]
			want := canonical(New(30, 0, measurements(), evaluations()).ForProfile(p))
			if got := canonical(snap.ForProfile(p)); got != want {
				t.Fatalf("round %d, profile %d at floor %v:\n got %s\nwant %s", round, i, p.MinNetMargin(), got, want)
			}
		}
	}
}

func TestSnapshotTypeHasNoAccountFields(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		for _, pkg := range accountPackages {
			if strings.HasSuffix(typ.PkgPath(), pkg) {
				t.Errorf("%s: type %s carries Account data", path, typ)
			}
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(path+"[]", typ.Elem())
		case reflect.Map:
			walk(path+"[key]", typ.Key())
			walk(path+"[]", typ.Elem())
		case reflect.Interface, reflect.Func, reflect.Chan:
			t.Errorf("%s: %s can hold anything, including Account data", path, typ)
		case reflect.Struct:
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				name := strings.ToLower(f.Name)
				for _, w := range accountWords {
					if strings.Contains(name, w) {
						t.Errorf("%s.%s: field name names Account data (%q)", path, f.Name, w)
					}
				}
				walk(path+"."+f.Name, f.Type)
			}
		}
	}
	walk("Snapshot", reflect.TypeOf(Snapshot{}))
	if !seen[reflect.TypeOf(estimators.FillLadder{})] || !seen[reflect.TypeOf(evaluate.HourMeasurement{})] {
		t.Fatal("walk did not reach the Fill ladders and hourly measurements; the test is not looking at the Snapshot")
	}
}

// TestSnapshotUnchangedByConcurrentConflictingOverlays is the shared
// object graph's contract: many Accounts with conflicting Profiles read one
// Snapshot at once, scribble over every evaluation, Quote, Fill ladder and
// measurement they are handed, filter and allocate, and the Snapshot reads
// back exactly as it was published. Run under -race, any shared write is
// also a reported race.
func TestSnapshotUnchangedByConcurrentConflictingOverlays(t *testing.T) {
	inMeasurements, inEvaluations := measurements(), evaluations()
	snap := New(30, 1_700_000_000_000, inMeasurements, inEvaluations)
	before := canonical(snap)

	// The constructor's arguments are the caller's; writing them must not
	// reach the Snapshot either.
	inMeasurements[0].Hours[0].NetMargin = -1
	inEvaluations[0].Best.Fill.Captured[0] = -1
	*inEvaluations[0].HalfLifeH = -1

	profiles := []evaluate.Profile{
		evaluate.GlobalAdmissionProfile(),
		personal(t, func(p *config.Config) { p.Members = false }),
		personal(t, func(p *config.Config) { p.BlacklistIDs = []int64{blacklisted, freeItem} }),
		personal(t, func(p *config.Config) { p.MinNetMargin = 0.1 }),
		personal(t, func(p *config.Config) { p.MinProfitPerSlot = 2_147_483_647 }),
		personal(t, func(p *config.Config) { p.Members = true; p.MinProfitPerSlot = 0 }),
	}
	cfg := config.Default()

	scribble := func(evs []evaluate.Evaluation, n int) {
		for i := range evs {
			ev := &evs[i]
			ev.Item.Name = "mutated"
			ev.Checks[0].Passed = !ev.Checks[0].Passed
			ev.Checks = append(ev.Checks, evaluate.Check{Name: "overlay"})
			*ev.HalfLifeH = float64(n)
			*ev.DriftPerHorizon = float64(n)
			*ev.LatestHigh = int64(n)
			ev.Best.Qty = n
			*ev.Best.FillH = float64(n)
			*ev.Best.SellH = float64(n)
			*ev.Best.BuyWaitH = float64(n)
			*ev.Best.RT.HoldH = float64(n)
			ev.Best.Fill.Captured[0] = float64(n)
			ev.Best.SellFill.Captured[0] = float64(n)
			ev.Best.Fill.Captured = append(ev.Best.Fill.Captured, float64(n))
			ev.Best = &evaluate.Quote{}
		}
	}

	var wg sync.WaitGroup
	for n := 0; n < 64; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			p := profiles[n%len(profiles)]
			for round := 0; round < 20; round++ {
				evs := snap.ForProfile(p)
				var passed []evaluate.Evaluation
				for _, ev := range evs {
					if ev.Rejected() == nil {
						passed = append(passed, ev)
					}
				}
				picks := evaluate.AllocateLive(passed, &cfg, p, int64(n)*1_000_000, n%8, map[int64]int64{freeItem: int64(n)})
				for i := range picks {
					picks[i].Quote.Fill.Captured = nil
					if picks[i].Eval.Best != nil {
						picks[i].Eval.Best.Fill.Captured[0] = -float64(n)
					}
				}
				scribble(evs, n)

				recommended := snap.Recommend(Live{Profile: p, Personal: evaluate.PersonalContext{Gold: int64(n) * 250_000, Slots: n % 9,
					Skip: map[int64]struct{}{int64(n % 5): {}}}})
				for i := range recommended {
					recommended[i].Quote.Fill.Captured[0] = -float64(n)
					recommended[i].Eval.Item.Name = "mutated"
					*recommended[i].Eval.LatestHigh = int64(-n)
				}

				all := snap.Evaluations()
				scribble(all, n)
				if one, ok := snap.Evaluation(freeItem); ok {
					one.Best.SellFill.Captured[1] = -1
					*one.LatestLow = -1
				}
				ms := snap.Measurements()
				for i := range ms {
					ms[i].Hours[0].NetMargin = float64(-n)
					ms[i].Hours = nil
				}
			}
		}(n)
	}
	wg.Wait()

	if after := canonical(snap); after != before {
		t.Fatalf("Snapshot changed under concurrent overlays:\nbefore %s\n after %s", before, after)
	}
}

// TestItemReturnsRequestOwnedCopiesAndNothingForAnOutsideItem pins the
// single-item read an on-demand Quote's snapshot path uses: both halves of a
// held item as copies the caller may change, and a miss -- never a fallback
// -- for an item the Snapshot does not hold both halves of.
func TestItemReturnsRequestOwnedCopiesAndNothingForAnOutsideItem(t *testing.T) {
	snap := New(30, 1_700_000_000_000, measurements(), evaluations())
	id := measurements()[0].ID

	ev, m, ok := snap.Item(id)
	if !ok || ev.Item.ID != id || m.ID != id {
		t.Fatalf("Item(%d) = %+v, %+v, %v", id, ev.Item, m.ID, ok)
	}
	ev.Best.Qty, ev.Checks[0].Passed = 1, !ev.Checks[0].Passed
	m.Hours[0] = evaluate.HourMeasurement{}
	again, againM, _ := snap.Item(id)
	if again.Best.Qty == 1 || again.Checks[0].Passed == ev.Checks[0].Passed || againM.Hours[0] == (evaluate.HourMeasurement{}) {
		t.Error("writing a returned copy changed the Snapshot")
	}

	if _, _, ok := snap.Item(987_654); ok {
		t.Error("Item reported an id the Snapshot does not hold")
	}
	// An evaluation without its measurement cannot be checked against a
	// Personal profile, so it is not a hit either.
	partial := New(30, 1_700_000_000_000, measurements()[1:], evaluations())
	if _, _, ok := partial.Item(id); ok {
		t.Error("Item reported an item with no retained measurement")
	}
}
