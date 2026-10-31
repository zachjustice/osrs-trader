package evaluate

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	"github.com/zachjustice/osrs-trader/internal/store"
)

// --- floor endpoints ---------------------------------------------------

func TestHourMarginFloorEndpoints(t *testing.T) {
	const floor = 0.01
	at := HourMeasurement{Fixed: true, NetMargin: floor}
	below := HourMeasurement{Fixed: true, NetMargin: math.Nextafter(floor, 0)}
	if !at.Passes(floor) {
		t.Error("an hour exactly at the margin floor must pass")
	}
	if below.Passes(floor) {
		t.Error("an hour just below the margin floor must fail")
	}
	// The fixed gates stay mandatory under the most permissive floor.
	unfixed := HourMeasurement{Fixed: false, NetMargin: 0.5}
	if unfixed.Passes(GlobalAdmissionProfile().minNetMargin) {
		t.Error("an hour failing a fixed gate passed under the global profile")
	}
}

func TestMinProfitFloorEndpoints(t *testing.T) {
	if !minProfitPasses(50_000, 50_000) {
		t.Error("cycle profit exactly at the floor must pass")
	}
	if minProfitPasses(math.Nextafter(50_000, 0), 50_000) {
		t.Error("cycle profit just below the floor must fail")
	}

	q := Quote{
		Buy: 100, Sell: 110, NetUnit: 10, Qty: 20, FullFlow: 1000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	}
	const limit = 1000
	cp := q.CycleProfit(limit)
	floorAt := int64(math.Floor(cp)) // the largest floor cp still reaches
	prefs := preferences.FallbackTemplate()

	prefs.MinProfitPerSlot = floorAt
	p, err := PersonalProfile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	if c := MinProfitCheck(q, limit, p); !c.Passed || c.Name != CheckMinProfit {
		t.Errorf("floor %d at cycle profit %v: got %+v, want a passing min_profit", floorAt, cp, c)
	}
	prefs.MinProfitPerSlot = floorAt + 1
	p, _ = PersonalProfile(prefs)
	if c := MinProfitCheck(q, limit, p); c.Passed {
		t.Errorf("floor %d above cycle profit %v: got %+v, want a failing min_profit", floorAt+1, cp, c)
	}
	if got, want := MinProfitCheck(q, limit, p).Detail, "cycle profit "+commaFloat0(cp)+" (min "+commaInt(floorAt+1)+")"; got != want {
		t.Errorf("detail: got %q want %q", got, want)
	}
}

// --- members and blacklist ---------------------------------------------

func TestMembersCheck(t *testing.T) {
	membersOn := newProfile(true, nil, 0, 0)
	membersOff := newProfile(false, nil, 0, 0)
	for _, tc := range []struct {
		name        string
		itemMembers bool
		p           Profile
		want        bool
	}{
		{"f2p item, members excluded", false, membersOff, true},
		{"f2p item, members included", false, membersOn, true},
		{"members item, members included", true, membersOn, true},
		{"members item, members excluded", true, membersOff, false},
		{"members item, global profile", true, GlobalAdmissionProfile(), true},
	} {
		c := MembersCheck(tc.itemMembers, tc.p)
		if c.Name != CheckMembers || c.Passed != tc.want {
			t.Errorf("%s: got %+v want passed=%v", tc.name, c, tc.want)
		}
	}
}

func TestBlacklistCheck(t *testing.T) {
	prefs := preferences.FallbackTemplate()
	prefs.BlacklistIDs = []int64{554, 13652}
	p, err := PersonalProfile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{554: false, 13652: false, 555: true} {
		c := BlacklistCheck(id, p)
		if c.Name != CheckBlacklist || c.Passed != want {
			t.Errorf("item %d: got %+v want passed=%v", id, c, want)
		}
	}
	if c := BlacklistCheck(554, GlobalAdmissionProfile()); !c.Passed {
		t.Errorf("the global profile blacklists nothing: got %+v", c)
	}
}

// --- the margin-persistence recount ------------------------------------

// multiMeasurement is a multi-hour measurement of `high` hours at a 5% net
// margin and `low` hours at 0.5%, every hour clearing the fixed gates, with
// distinct edge flows per group so the passing-hour medians show which hours
// were counted.
func multiMeasurement(high, low int) PrefilterMeasurement {
	m := PrefilterMeasurement{ID: 1, Name: "x", Limit: 100, PrefilterPath: prefilterPathMulti}
	for range high {
		m.Hours = append(m.Hours, HourMeasurement{Spread: 0.07, Vol: 1000, EdgeFlow: 50_000, NetMargin: 0.05, Fixed: true})
	}
	for range low {
		m.Hours = append(m.Hours, HourMeasurement{Spread: 0.03, Vol: 9000, EdgeFlow: 90_000, NetMargin: 0.005, Fixed: true})
	}
	return m
}

func TestMinNetMarginRecountsPersistence(t *testing.T) {
	prefs := preferences.FallbackTemplate() // min_net_margin 0.01
	personal, err := PersonalProfile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	global := GlobalAdmissionProfile()

	// 12 of 24 hours clear 1%: exactly the pass fraction, admitted.
	atHalf := multiMeasurement(12, 12)
	if c := MinNetMarginCheck(atHalf, global); !c.Passed {
		t.Fatalf("global profile: got %+v, want every hour counted", c)
	}
	c := MinNetMarginCheck(atHalf, personal)
	if !c.Passed {
		t.Errorf("12/24 at the floor: got %+v, want admitted at exactly the pass fraction", c)
	}
	if want := "12/24 multi hours pass at net margin >= 0.01 (need 0.5)"; c.Detail != want {
		t.Errorf("detail: got %q want %q", c.Detail, want)
	}

	// 11 of 24: just below the pass fraction, rejected by the recount even
	// though every hour cleared the global profile.
	belowHalf := multiMeasurement(11, 13)
	if c := MinNetMarginCheck(belowHalf, global); !c.Passed {
		t.Fatalf("global profile: got %+v", c)
	}
	if c := MinNetMarginCheck(belowHalf, personal); c.Passed {
		t.Errorf("11/24 at the floor: got %+v, want rejected", c)
	}

	// The ranking statistics are recounted too: under the personal floor only
	// the 5% hours are passing hours, so the medians are theirs alone.
	globalItems := AdmitPrefilter([]PrefilterMeasurement{atHalf}, global)
	personalItems := AdmitPrefilter([]PrefilterMeasurement{atHalf}, personal)
	if len(globalItems) != 1 || len(personalItems) != 1 {
		t.Fatalf("admitted: global %v personal %v", globalItems, personalItems)
	}
	if got := personalItems[0]; got.EdgeFlow != 50_000 || got.Vol1h != 1000 || got.Spread1h != 0.07 {
		t.Errorf("personal medians: got %+v, want the 5%% hours' 50000/1000/0.07", got)
	}
	if got := globalItems[0]; got.EdgeFlow != 70_000 {
		t.Errorf("global median edge flow: got %v want 70000 (all 24 hours)", got.EdgeFlow)
	}

	// The one-hour fallback applies the same floor to its single hour.
	oneAt := PrefilterMeasurement{PrefilterPath: prefilterPathOneH, Hours: []HourMeasurement{{Fixed: true, NetMargin: 0.01}}}
	oneBelow := PrefilterMeasurement{PrefilterPath: prefilterPathOneH, Hours: []HourMeasurement{{Fixed: true, NetMargin: math.Nextafter(0.01, 0)}}}
	if !MinNetMarginCheck(oneAt, personal).Passed || MinNetMarginCheck(oneBelow, personal).Passed {
		t.Error("1h fallback: want at-floor admitted and just-below rejected")
	}
	if MinNetMarginCheck(PrefilterMeasurement{PrefilterPath: prefilterPathOneH}, global).Passed {
		t.Error("an item absent from the live snapshot passed the 1h gate")
	}
}

// TestMinNetMarginMatchesPrefilter pins the recount to the Prefilter itself:
// the same hours, read from the store and admitted by PrefilterFromMetrics
// under the configuration's floor, agree with the check over the global
// measurement, at the pass-fraction boundary on both sides.
func TestMinNetMarginMatchesPrefilter(t *testing.T) {
	limit := int64(1000)
	mapping := []MappingItem{{ID: 1, Name: "at half", Limit: &limit}, {ID: 2, Name: "below half", Limit: &limit}}
	hourly := map[int64][]store.HourlyMetric{
		1: marginRows(12, 12),
		2: marginRows(11, 13),
	}
	cfg := &config.Config{Members: true, MinNetMargin: 0.01}
	direct, _ := PrefilterFromMetrics(mapping, nil, cfg, hourly, nil)
	if got := idsOf(direct); !reflect.DeepEqual(got, []int64{1}) {
		t.Fatalf("PrefilterFromMetrics admitted %v, want [1]", got)
	}
	measured := MeasurePrefilter(mapping, nil, hourly)
	if len(measured) != 2 {
		t.Fatalf("global profile measured %d items, want both", len(measured))
	}
	for _, m := range measured {
		want := slices.Contains(idsOf(direct), m.ID)
		if got := MinNetMarginCheck(m, ConfigProfile(cfg)).Passed; got != want {
			t.Errorf("item %d: check passed=%v, Prefilter admitted=%v", m.ID, got, want)
		}
	}
	if got := AdmitPrefilter(measured, ConfigProfile(cfg)); !reflect.DeepEqual(got, direct) {
		t.Errorf("AdmitPrefilter:\n got %+v\nwant %+v", got, direct)
	}
}

// marginRows is `high` store hours priced at a 7.8% net margin and `low` at
// 0.94%, all clearing the fixed volume and edge-flow gates.
func marginRows(high, low int) []store.HourlyMetric {
	bid, askHigh, askLow := 1000.0, 1100.0, 1030.0
	var rows []store.HourlyMetric
	for range high {
		rows = append(rows, store.HourlyMetric{AskQ: &askHigh, BidQ: &bid, Volume: 1000})
	}
	for range low {
		rows = append(rows, store.HourlyMetric{AskQ: &askLow, BidQ: &bid, Volume: 5000})
	}
	return rows
}

// --- profiles ----------------------------------------------------------

func TestPersonalProfileRefusesIncoherentPreferences(t *testing.T) {
	for name, mutate := range map[string]func(*preferences.Preferences){
		"negative margin":   func(p *preferences.Preferences) { p.MinNetMargin = -0.01 },
		"negative profit":   func(p *preferences.Preferences) { p.MinProfitPerSlot = -1 },
		"nil blacklist":     func(p *preferences.Preferences) { p.BlacklistIDs = nil },
		"non-positive item": func(p *preferences.Preferences) { p.BlacklistIDs = []int64{0} },
	} {
		p := preferences.FallbackTemplate()
		mutate(&p)
		if _, err := PersonalProfile(p); err == nil {
			t.Errorf("%s: PersonalProfile accepted an incoherent value", name)
		}
	}
}

// TestPersonalProfileOnlyNarrows: an item a personal profile admits is
// admitted by the global profile, on every admission check, so a snapshot
// measured globally never lacks an item an Account would see.
func TestPersonalProfileOnlyNarrows(t *testing.T) {
	prefs := preferences.FallbackTemplate()
	prefs.Members = false
	prefs.BlacklistIDs = []int64{3}
	prefs.MinNetMargin = 0.2
	personal, err := PersonalProfile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	mapping, oneHour, hourly := marginMarket(40)
	for _, m := range MeasurePrefilter(mapping, oneHour, hourly) {
		for i, c := range AdmissionChecks(m, personal) {
			g := AdmissionChecks(m, GlobalAdmissionProfile())[i]
			if c.Passed && !g.Passed {
				t.Errorf("item %d: %s passes personally but not globally", m.ID, c.Name)
			}
		}
	}
}

func TestConfigProfileIsTheTemplateProfile(t *testing.T) {
	cfg := config.Default()
	cfg.Members = false
	cfg.BlacklistIDs = []int64{5, 5, 9}
	cfg.MinNetMargin = 0.02
	tmpl, err := preferences.Template(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	personal, err := PersonalProfile(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ConfigProfile(&cfg), personal) {
		t.Errorf("ConfigProfile %+v differs from the profile of its own template %+v", ConfigProfile(&cfg), personal)
	}
}

// --- equivalence: personal over global == the existing model ------------

// marginMarket is a market of n items with more gate survivors than
// MaxPrefilterItems once n is large, where the margin floor decides both
// admission (the persistence count) and rank (the passing-hour medians):
// item i has 6+i%19 hours at 7.8% and the rest at 0.94% with a larger edge
// flow. Every third item is members; every fifth falls back to the 1h gate,
// alternating a high- and a low-margin live hour.
func marginMarket(n int) ([]MappingItem, map[int64]OneHourSnapshot, map[int64][]store.HourlyMetric) {
	limit := int64(500)
	bid, askHigh, askLow := 1000.0, 1100.0, 1030.0
	mapping := make([]MappingItem, 0, n)
	oneHour := make(map[int64]OneHourSnapshot)
	hourly := make(map[int64][]store.HourlyMetric)
	for i := range n {
		id := int64(i + 1)
		mapping = append(mapping, MappingItem{ID: id, Name: "item", Limit: &limit, Members: i%3 == 0})
		if i%5 == 0 {
			ask := &askHigh
			if i%10 == 0 {
				ask = &askLow
			}
			oneHour[id] = OneHourSnapshot{AvgHighPrice: ask, AvgLowPrice: &bid, HighPriceVolume: float64(3000 + i), LowPriceVolume: 3000}
			continue
		}
		high := 6 + i%19
		rows := marginRows(high, PrefilterMinHistoryHours-high)
		for j := range rows {
			rows[j].Volume += int64(i) // distinct edge flows, so rank is not a tie
		}
		hourly[id] = rows
	}
	return mapping, oneHour, hourly
}

func TestAdmitPrefilterMatchesPrefilterAcrossTruncation(t *testing.T) {
	mapping, oneHour, hourly := marginMarket(3 * MaxPrefilterItems)
	measured := MeasurePrefilter(mapping, oneHour, hourly)
	if len(measured) <= MaxPrefilterItems {
		t.Fatalf("global measurement kept %d items; the case must exceed MaxPrefilterItems", len(measured))
	}

	for name, mutate := range map[string]func(*preferences.Preferences){
		"default preferences": func(*preferences.Preferences) {},
		"f2p, blacklist, 2% margin": func(p *preferences.Preferences) {
			p.Members = false
			p.BlacklistIDs = []int64{2, 4, 8, 16, 32}
			p.MinNetMargin = 0.02
		},
		"global floors": func(p *preferences.Preferences) { p.MinNetMargin = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			prefs := preferences.FallbackTemplate()
			mutate(&prefs)
			personal, err := PersonalProfile(prefs)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Members: prefs.Members, BlacklistIDs: prefs.BlacklistIDs, MinNetMargin: prefs.MinNetMargin}
			want, _ := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
			got := AdmitPrefilter(measured, personal)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("AdmitPrefilter differs from PrefilterFromMetrics:\n got ids %v\nwant ids %v", idsOf(got), idsOf(want))
			}
		})
	}

	// Not vacuous: the default floor really does reorder and re-admit.
	global := AdmitPrefilter(measured, GlobalAdmissionProfile())
	personal, _ := PersonalProfile(preferences.FallbackTemplate())
	if reflect.DeepEqual(idsOf(global), idsOf(AdmitPrefilter(measured, personal))) {
		t.Error("the margin floor changed nothing; the case does not exercise the recount")
	}
}

// TestMarginAdmissionIsSharedByProfilesAtOneFloor builds one ranked
// admission and applies it to profiles that differ in everything but the
// margin floor. Each must get the Prefilter's own answer, including the
// items a blacklist or members exclusion lets past MaxPrefilterItems.
func TestMarginAdmissionIsSharedByProfilesAtOneFloor(t *testing.T) {
	mapping, oneHour, hourly := marginMarket(3 * MaxPrefilterItems)
	measured := MeasurePrefilter(mapping, oneHour, hourly)
	const floor = 0.02
	shared := AdmitAtMargin(measured, floor)
	unfiltered := preferences.FallbackTemplate()
	unfiltered.Members, unfiltered.BlacklistIDs, unfiltered.MinNetMargin = true, []int64{}, floor
	openProfile, err := PersonalProfile(unfiltered)
	if err != nil {
		t.Fatal(err)
	}
	var topIDs []int64
	for _, item := range shared.Admit(openProfile)[:50] {
		topIDs = append(topIDs, item.ID)
	}
	for name, mutate := range map[string]func(*preferences.Preferences){
		"members":                 func(*preferences.Preferences) {},
		"free-to-play":            func(p *preferences.Preferences) { p.Members = false },
		"top 50 blacklisted":      func(p *preferences.Preferences) { p.BlacklistIDs = topIDs },
		"f2p and top blacklisted": func(p *preferences.Preferences) { p.Members = false; p.BlacklistIDs = topIDs },
	} {
		t.Run(name, func(t *testing.T) {
			prefs := preferences.FallbackTemplate()
			prefs.MinNetMargin = floor
			mutate(&prefs)
			personal, err := PersonalProfile(prefs)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Members: prefs.Members, BlacklistIDs: prefs.BlacklistIDs, MinNetMargin: prefs.MinNetMargin}
			want, _ := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
			if got := shared.Admit(personal); !reflect.DeepEqual(got, want) {
				t.Errorf("shared admission differs from PrefilterFromMetrics:\n got ids %v\nwant ids %v", idsOf(got), idsOf(want))
			}
		})
	}

	defer func() {
		if recover() == nil {
			t.Error("an admission applied to a profile at another floor did not panic")
		}
	}()
	shared.Admit(GlobalAdmissionProfile())
}

// BenchmarkAdmitPrefilter is one Recommendation's admission at production
// scale: about 4,500 measured items over the Prefilter's 168 hours, a
// quarter of them persistent enough to admit, as on the production host.
func BenchmarkAdmitPrefilter(b *testing.B) {
	const items, hours = 4500, int(PrefilterWindowHours)
	limit := int64(500)
	mapping := make([]MappingItem, 0, items)
	hourly := make(map[int64][]store.HourlyMetric, items)
	for i := range items {
		id := int64(i + 1)
		mapping = append(mapping, MappingItem{ID: id, Name: "item", Limit: &limit, Members: i%3 == 0})
		high := i % (hours / 2)
		if i%4 == 0 {
			high += hours / 2
		}
		rows := marginRows(high, hours-high)
		for j := range rows {
			rows[j].Volume += int64(i + j)
		}
		hourly[id] = rows
	}
	measured := MeasurePrefilter(mapping, nil, hourly)
	personal, err := PersonalProfile(preferences.FallbackTemplate())
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		AdmitPrefilter(measured, personal)
	}
}

// TestAdmitPrefilterMatchesFrozenFixtures runs every prefilter_full.json
// case both ways: the Prefilter under the case's configuration, and the
// case's preferences applied to the global measurement.
func TestAdmitPrefilterMatchesFrozenFixtures(t *testing.T) {
	var cases []prefilterFullFixtureCase
	loadFixture(t, "prefilter_full.json", &cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			mapping := make([]MappingItem, len(c.Input.Mapping))
			for i, m := range c.Input.Mapping {
				mapping[i] = m.toMappingItem()
			}
			oneHour := make(map[int64]OneHourSnapshot, len(c.Input.OneHour))
			for k, v := range c.Input.OneHour {
				oneHour[parseItemID(t, k)] = v.toSnapshot()
			}
			var hourly map[int64][]store.HourlyMetric
			if c.Input.HistoryHours != nil {
				hourly = make(map[int64][]store.HourlyMetric)
				high, low := 200.0, 100.0
				for _, m := range mapping {
					rows := make([]store.HourlyMetric, *c.Input.HistoryHours)
					for i := range rows {
						rows[i] = store.HourlyMetric{AskQ: &high, BidQ: &low, Volume: 1000}
					}
					hourly[m.ID] = rows
				}
			}
			prefs := preferences.FallbackTemplate()
			if c.Input.Members != nil {
				prefs.Members = *c.Input.Members
			}
			if c.Input.BlacklistIDs != nil {
				prefs.BlacklistIDs = c.Input.BlacklistIDs
			}
			personal, err := PersonalProfile(prefs)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Members: prefs.Members, BlacklistIDs: prefs.BlacklistIDs, MinNetMargin: prefs.MinNetMargin}

			want, _ := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
			got := AdmitPrefilter(MeasurePrefilter(mapping, oneHour, hourly), personal)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got ids %v\nwant ids %v", idsOf(got), idsOf(want))
			}
			// And both are still the frozen output.
			var wantIDs []int64
			var rows []prefilterOutRow
			if json.Unmarshal(c.Output, &rows) == nil {
				for _, r := range rows {
					wantIDs = append(wantIDs, r.ID)
				}
			} else if err := json.Unmarshal(c.Output, &wantIDs); err != nil {
				t.Fatalf("unmarshal output: %v", err)
			}
			if !reflect.DeepEqual(idsOf(got), wantIDs) && !(len(wantIDs) == 0 && len(got) == 0) {
				t.Errorf("frozen ids moved: got %v want %v", idsOf(got), wantIDs)
			}
		})
	}
}

// TestApplyProfileMatchesEvaluateOnFrozenFixtures: scoring every
// evaluate_cases.json item once under the global profile and applying a
// profile afterwards gives exactly the Evaluation Evaluate returns under
// that profile -- check table, rejection reason, selected Quote and all its
// numbers -- and so exactly the same browse and live allocation.
func TestApplyProfileMatchesEvaluateOnFrozenFixtures(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)

	for _, defaults := range []bool{false, true} {
		var direct, applied []Evaluation
		var cfg *config.Config
		for _, c := range cases {
			item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
			s5m, s1h, lat := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest()
			cfg = c.toConfig()
			profile := ConfigProfile(cfg)
			if defaults {
				prefs := preferences.FallbackTemplate()
				var err error
				if profile, err = PersonalProfile(prefs); err != nil {
					t.Fatal(err)
				}
				cfg.Members, cfg.BlacklistIDs = prefs.Members, prefs.BlacklistIDs
				cfg.MinProfitPerSlot, cfg.MinNetMargin = prefs.MinProfitPerSlot, prefs.MinNetMargin
			}

			want := Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now)
			global := EvaluateGlobal(item, s5m, s1h, lat, cfg, c.Input.Now)
			globalChecks := slices.Clone(global.Checks)
			got := ApplyProfile(global, profile)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s (defaults=%v): ApplyProfile(EvaluateGlobal) differs from Evaluate\n got checks %+v rejected %v\nwant checks %+v rejected %v",
					c.Name, defaults, got.Checks, derefStr(got.Rejected()), want.Checks, derefStr(want.Rejected()))
			}
			if !reflect.DeepEqual(global.Checks, globalChecks) {
				t.Errorf("%s: ApplyProfile modified the shared Evaluation", c.Name)
			}
			if want.Best != nil {
				for _, ch := range global.Checks {
					if ch.Name == CheckMinProfit && !strings.HasSuffix(ch.Detail, "(min 0)") {
						t.Errorf("%s: global min_profit detail %q, want the zero floor", c.Name, ch.Detail)
					}
				}
			}
			direct = append(direct, want)
			applied = append(applied, got)
		}

		if !reflect.DeepEqual(Allocate(applied, cfg, ConfigProfile(cfg), nil), Allocate(direct, cfg, ConfigProfile(cfg), nil)) {
			t.Errorf("defaults=%v: browse allocation differs", defaults)
		}
		live := func(evals []Evaluation) []Pick {
			return AllocateLive(evals, cfg, ConfigProfile(cfg), cfg.AvailableGold, cfg.NSlots, map[int64]int64{})
		}
		if !reflect.DeepEqual(live(applied), live(direct)) {
			t.Errorf("defaults=%v: live allocation differs", defaults)
		}
		if !defaults && len(Allocate(direct, cfg, ConfigProfile(cfg), nil)) == 0 {
			t.Error("no fixture case reached allocation; the comparison is vacuous")
		}
	}
}

// TestApplyPersonalProfilePutsAdmissionChecksFirst pins the single-item
// read's check table: the Prefilter's own three admission checks, in its
// order, ahead of the evaluator's with min_profit re-run -- so Rejected names
// what an Account's own preferences fail first.
func TestApplyPersonalProfilePutsAdmissionChecksFirst(t *testing.T) {
	ev := Evaluation{
		Item:   ItemMeta{ID: 7, Limit: 100, Members: true},
		Best:   &Quote{Buy: 100, Sell: 110, NetUnit: 5, Qty: 10},
		Checks: []Check{{Name: "liquidity", Passed: false, Detail: "thin"}},
	}
	m := multiMeasurement(1200, 1000)
	m.ID, m.Members = 7, true

	names := func(e Evaluation) []string {
		var out []string
		for _, c := range e.Checks {
			out = append(out, c.Name)
		}
		return out
	}
	open := ApplyPersonalProfile(ev, m, GlobalAdmissionProfile())
	if got := names(open); !reflect.DeepEqual(got, []string{CheckBlacklist, CheckLimit, CheckMembers, CheckPrefilter, CheckMinNetMargin, "liquidity"}) {
		t.Errorf("checks = %v, want blacklist, limit, members, prefilter, min_net_margin, then the evaluator's", got)
	}
	if r := open.Rejected(); r == nil || *r != "liquidity" {
		t.Errorf("rejected = %v under the permissive profile, want the fixed liquidity failure", r)
	}

	f2p := newProfile(false, []int64{7}, 0, 0)
	if r := ApplyPersonalProfile(ev, m, f2p).Rejected(); r == nil || *r != CheckBlacklist {
		t.Errorf("rejected = %v, want blacklist first when both it and members fail", r)
	}
	if r := ApplyPersonalProfile(ev, m, newProfile(false, nil, 0, 0)).Rejected(); r == nil || *r != CheckMembers {
		t.Errorf("rejected = %v, want members", r)
	}
	if r := ApplyPersonalProfile(ev, m, newProfile(true, nil, 0.9, 0)).Rejected(); r == nil || *r != CheckMinNetMargin {
		t.Errorf("rejected = %v, want min_net_margin for a floor no hour clears", r)
	}
	// An item no hour of which clears even the global gate is outside the
	// Prefilter whatever the Account's floor, and says so before any floor.
	quiet := m
	quiet.Hours = []HourMeasurement{MeasureHour(nil, nil, 0)}
	if r := ApplyPersonalProfile(ev, quiet, GlobalAdmissionProfile()).Rejected(); r == nil || *r != CheckPrefilter {
		t.Errorf("rejected = %v for an item the global gate drops, want prefilter", r)
	}
	if len(ev.Checks) != 1 {
		t.Errorf("input Evaluation was modified: %v", ev.Checks)
	}
}

// TestMeasureItemMatchesMeasurePrefilterAndKeepsWhatItDrops pins that the
// single-item measurement is MeasurePrefilter's own for an admitted item, and
// is still made for one the global profile would not admit.
func TestMeasureItemMatchesMeasurePrefilterAndKeepsWhatItDrops(t *testing.T) {
	mapping, oneHour, hourly := marginMarket(3)
	measured := MeasurePrefilter(mapping, oneHour, hourly)
	if len(measured) == 0 {
		t.Fatal("fixture admits nothing")
	}
	for _, want := range measured {
		var item MappingItem
		for _, m := range mapping {
			if m.ID == want.ID {
				item = m
			}
		}
		if got := MeasureItem(item, hourly[item.ID], oneHour); !reflect.DeepEqual(got, want) {
			t.Errorf("MeasureItem(%d) = %+v, want MeasurePrefilter's %+v", item.ID, got, want)
		}
	}

	// A members item is dropped by a free-to-play profile, never by this.
	none := MappingItem{ID: 99_999, Name: "No history", Members: true}
	if got := MeasureItem(none, nil, nil); got.ID != 99_999 || !got.Members || got.PrefilterPath != prefilterPathOneH || len(got.Hours) != 0 {
		t.Errorf("measurement of an unmeasurable item = %+v, want its identity and no hours", got)
	}
}
