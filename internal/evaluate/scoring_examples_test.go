package evaluate

import (
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/store"
)

// Worked examples for the scoring settings whose only other guard was a
// declaration check. Each pair of cases sits one step either side of a
// decision, so moving the setting behind it changes an outcome here.

const exampleNow = 1_700_000_000.0

// exampleMarket is a day of five-minute buckets ending at exampleNow, flat
// at bid 100 and ask 200. Bucket i trades 10 units a side when traded(i)
// and nothing otherwise.
func exampleMarket(traded func(i int) bool) series.MarketSeries {
	const n = 288
	bid, ask := make([]float64, n), make([]float64, n)
	bidVol, askVol := make([]float64, n), make([]float64, n)
	for i := range n {
		bid[i], ask[i] = math.NaN(), math.NaN()
		if traded(i) {
			bid[i], ask[i], bidVol[i], askVol[i] = 100, 200, 10, 10
		}
	}
	return series.New(int64(exampleNow)-(n-1)*300, 300, bid, ask, bidVol, askVol)
}

// lastBuckets trades only the final n buckets of exampleMarket's day.
func lastBuckets(n int) func(int) bool {
	return func(i int) bool { return i >= 288-n }
}

func exampleConfig(sellWindowH float64) *config.Config {
	cfg := config.Default()
	cfg.HorizonHours, cfg.SellWindowHours = 1, sellWindowH
	return &cfg
}

func evaluateExample(s5m, s1h series.MarketSeries, latest *Latest, sellWindowH float64) Evaluation {
	return Evaluate(ItemMeta{ID: 2, Name: "example", Limit: 1000}, s5m, s1h, latest, exampleConfig(sellWindowH), exampleNow)
}

// checkNamed returns the named row of ev's check table, failing with the
// rows that are there when it is missing.
func checkNamed(t *testing.T, ev Evaluation, name string) Check {
	t.Helper()
	for _, c := range ev.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s check in %v", name, checkNames(ev.Checks))
	return Check{}
}

// A day holds 288 five-minute buckets. An item that traded in 28 of them
// traded in under a tenth of the day; 29 is just over a tenth.
func TestCoverageNeedsATenthOfTheDaysBuckets(t *testing.T) {
	for _, tc := range []struct {
		traded int
		want   bool
	}{{28, false}, {29, true}} {
		s := exampleMarket(lastBuckets(tc.traded))
		got := checkNamed(t, evaluateExample(s, s.To1h(), nil, 1), "coverage")
		if got.Passed != tc.want {
			t.Errorf("%d of 288 buckets traded: coverage passed %v, want %v (%s)", tc.traded, got.Passed, tc.want, got.Detail)
		}
	}
}

// A /latest side last traded an hour ago is still current; a second older
// is stale, even when the other side traded moments ago.
func TestStalenessAllowsAnHourOldSide(t *testing.T) {
	s := exampleMarket(func(int) bool { return true })
	for _, tc := range []struct {
		ageS int64
		want bool
	}{{3600, true}, {3601, false}} {
		highTS, lowTS := int64(exampleNow)-tc.ageS, int64(exampleNow)-10
		high, low := int64(200), int64(100)
		latest := &Latest{High: &high, Low: &low, HighTS: &highTS, LowTS: &lowTS}
		got := checkNamed(t, evaluateExample(s, s.To1h(), latest, 1), "staleness")
		if got.Passed != tc.want {
			t.Errorf("ask side %ds old: staleness passed %v, want %v (%s)", tc.ageS, got.Passed, tc.want, got.Detail)
		}
	}
}

// Equal volume in three buckets puts a third of the window in each, too
// much for one bucket; spread over four, each holds a quarter.
func TestVolumeConcentrationRejectsAThirdInOneBucket(t *testing.T) {
	for _, tc := range []struct {
		buckets int
		want    bool
	}{{3, false}, {4, true}} {
		s := exampleMarket(lastBuckets(tc.buckets))
		got := checkNamed(t, evaluateExample(s, s.To1h(), nil, 1), "volume_concentration")
		if got.Passed != tc.want {
			t.Errorf("volume in %d equal buckets: volume_concentration passed %v, want %v (%s)",
				tc.buckets, got.Passed, tc.want, got.Detail)
		}
	}
}

// The mean-reversion fit reads five-minute midpoints once there are two
// hours of them (24), and the hourly rollup below that.
func TestMeanReversionFitsFiveMinuteMidsFromTwoHoursOfThem(t *testing.T) {
	for _, tc := range []struct {
		mids int
		want string
	}{{23, "1h"}, {24, "5m"}} {
		s := exampleMarket(lastBuckets(tc.mids))
		if got := evaluateExample(s, s.To1h(), nil, 1).OUSource; got != tc.want {
			t.Errorf("%d five-minute midpoints: fit on %q, want %q", tc.mids, got, tc.want)
		}
	}
}

// historyMarket gives the two histories opposing sale outcomes for a 100 ->
// 200 flip. The five-minute grid of n buckets ending at exampleNow asks 200
// in every bucket, so every bid touch sells. The hourly rollup, two days of
// it, never asks above 190, so nothing ever sells. The round trip's sale
// probability therefore names the history it was fitted on.
func historyMarket(n int) (s5m, s1h series.MarketSeries) {
	const hours = 48
	return flatMarket(n, 300, 200), flatMarket(hours, 3600, 190)
}

// flatMarket is n buckets of bucketS seconds ending at exampleNow, each
// trading 10 units at bid 100 and 10 at ask.
func flatMarket(n int, bucketS int64, ask float64) series.MarketSeries {
	bid, asks, vol := make([]float64, n), make([]float64, n), make([]float64, n)
	for i := range n {
		bid[i], asks[i], vol[i] = 100, ask, 10
	}
	return series.New(int64(exampleNow)-int64(n-1)*bucketS, bucketS, bid, asks, vol, vol)
}

// roundTripOf is the Best Quote's round trip, failing when nothing priced.
func roundTripOf(t *testing.T, ev Evaluation) estimators.RoundTripResult {
	t.Helper()
	if ev.Best == nil {
		t.Fatalf("no Quote priced; checks %v", ev.Checks)
	}
	if ev.Best.Buy != 100 || ev.Best.Sell != 200 {
		t.Fatalf("Quote priced %d -> %d, want the market's 100 -> 200", ev.Best.Buy, ev.Best.Sell)
	}
	return ev.Best.RT
}

// With a one-hour sell window a bid touch is a usable start only when a full
// hour (12 buckets) of later asks follows it, so 19 buckets hold seven
// starts and 20 hold eight. Seven is too few to trust and the round trip is
// refitted on the hourly rollup, which never sold and whose 48 hours hold 47
// starts; eight stay on the five-minute history, which always did.
func TestRoundTripNeedsEightFiveMinuteStarts(t *testing.T) {
	for _, tc := range []struct {
		starts int
		wantP  float64
		wantN  int
	}{{7, 0, 47}, {8, 1, 8}} {
		s5m, s1h := historyMarket(tc.starts + 12)
		rt := roundTripOf(t, evaluateExample(s5m, s1h, nil, 1))
		if rt.Est.P != tc.wantP || rt.NConditioning != tc.wantN {
			t.Errorf("%d five-minute starts: sale probability %v over %d starts, want %v over %d",
				tc.starts, rt.Est.P, rt.NConditioning, tc.wantP, tc.wantN)
		}
	}
}

// A day of five-minute history leaves 144 starts under a 12-hour sell
// window, and the round trip stays on it. A 13-hour window is long enough
// that the round trip reads the hourly rollup outright.
func TestRoundTripReadsHourlyHistoryPastTwelveHourSellWindows(t *testing.T) {
	for _, tc := range []struct {
		sellWindowH float64
		wantP       float64
	}{{12, 1}, {13, 0}} {
		s5m, s1h := historyMarket(288)
		rt := roundTripOf(t, evaluateExample(s5m, s1h, nil, tc.sellWindowH))
		if rt.Est.P != tc.wantP {
			t.Errorf("%vh sell window: sale probability %v over %d starts, want %v",
				tc.sellWindowH, rt.Est.P, rt.NConditioning, tc.wantP)
		}
	}
}

// The multi-hour Prefilter reads a week of stored history at a low bid
// quantile. An hour six days old is still inside that week. Each hour's five
// equal-volume bids of 100, 100, 130, 130 and 130 average 118, but a buyer
// waiting at the low end of the hour fills at 100, and that is the level the
// history must report.
func TestPrefilterHistoryKeepsTheWeekAtTheLowBidLevel(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "market.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	const itemID = 1
	hour := int64(exampleNow) / 3600 * 3600
	now := float64(hour + 1800)
	hours := []int64{hour - 144*3600, hour - 3600}
	for _, h := range hours {
		for i, bid := range []int64{100, 100, 130, 130, 130} {
			ask := int64(200)
			row := store.Row{AvgHighPrice: &ask, AvgLowPrice: &bid, HighPriceVolume: 10, LowPriceVolume: 10}
			if _, err := s.InsertWindow(h+int64(i)*300, map[int64]store.Row{itemID: row}); err != nil {
				t.Fatal(err)
			}
		}
	}

	history, err := PrefilterHistory(s, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := history[itemID]
	var gotHours []int64
	for _, r := range rows {
		gotHours = append(gotHours, r.TS)
	}
	if !reflect.DeepEqual(gotHours, hours) {
		t.Fatalf("history hours %v, want the six-day-old and the latest hour %v", gotHours, hours)
	}
	for _, r := range rows {
		if r.BidQ == nil || *r.BidQ != 100 {
			t.Errorf("hour %d priced its bid at %v, want 100", r.TS, r.BidQ)
		}
	}
}

// Half the historical starts capture 8 units and half 12.5, a mean capacity
// of 10.25, and the sell side absorbs a full flow of eight. The search
// looks past the mean, to 20.5 units, rounded up to a whole order of 21;
// the eight-unit flow does not raise that. A buy limit of 15 caps it, and a
// limit above 21 does not bind.
func TestSizeSearchCeilingOnAFractionalCapacity(t *testing.T) {
	fill := estimators.FillLadder{Captured: []float64{8, 12.5}}
	if got := fill.Capacity(); got != 10.25 {
		t.Fatalf("capacity %v, want 10.25", got)
	}

	// A single recent bucket with this volume contributes eight units over
	// a one-hour horizon after the same decayed-grid normalization SizeQty
	// uses. The order-fill ladder above is deliberately separate: it makes
	// the search bound's historical capacity a fractional 10.25 units.
	const horizonH = 1.0
	var gridWeight float64
	for age := 0; age < 288; age++ {
		gridWeight += math.Pow(0.5, float64(age)*Bucket5mHours/VolumeHalfLifeH)
	}
	flowPerBucket := 8 * gridWeight / (horizonH / Bucket5mHours)
	s := exampleMarketVolumes(map[int]float64{287: flowPerBucket})
	curve, err := estimators.NewFillCurve(s, series.Bid, 100, estimators.NewWindow(horizonH), exampleNow, estimators.BuyQueueShare)
	if err != nil {
		t.Fatal(err)
	}
	sellCurve := estimators.NewSellFillCurve(s, 100, 200, estimators.NewWindow(horizonH), exampleNow, estimators.SellQueueShare)
	richVolumes := make(map[int]float64, 288)
	for i := range 288 {
		richVolumes[i] = 100
	}
	joint := estimators.NewJointPaths(exampleMarketVolumes(richVolumes), 100, 200, estimators.NewWindow(horizonH), estimators.NewWindow(horizonH), exampleNow, 1, 1)
	base := Quote{
		Buy: 100, Sell: 200, NetUnit: 100,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
		HorizonH: horizonH, SellWindowH: horizonH,
		Fill: fill, SellFill: estimators.FillLadder{Captured: []float64{100}},
		Joint: joint,
	}
	limit := func(n int64) *int64 { return &n }
	for _, tc := range []struct {
		name           string
		limit          *int64
		wantCeiling    int
		wantConsidered int
	}{
		{"no limit", nil, 21, 11},
		{"binding limit", limit(15), 15, 9},
		{"loose limit", limit(40), 21, 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SizeQty(s, curve, sellCurve, base, horizonH, exampleNow, tc.limit)
			if math.Abs(got.FullFlow-8) > 1e-9 {
				t.Fatalf("full flow %v, want 8", got.FullFlow)
			}
			if ceiling := sizeCeiling(fill.Capacity(), got.FullFlow, tc.limit); ceiling != tc.wantCeiling {
				t.Fatalf("search ceiling %d, want %d", ceiling, tc.wantCeiling)
			}
			if got.Qty != tc.wantCeiling {
				t.Errorf("search chose %d, want its endpoint %d", got.Qty, tc.wantCeiling)
			}
			if got.Considered != tc.wantConsidered {
				t.Errorf("search considered %d candidates, want %d through ceiling %d", got.Considered, tc.wantConsidered, tc.wantCeiling)
			}
		})
	}
}

// exampleMarketVolumes is exampleMarket with the supplied same-side volume
// at each traded bucket. It leaves all other buckets untraded.
func exampleMarketVolumes(volumes map[int]float64) series.MarketSeries {
	const n = 288
	bid, ask := make([]float64, n), make([]float64, n)
	bidVol, askVol := make([]float64, n), make([]float64, n)
	for i := range n {
		bid[i], ask[i] = math.NaN(), math.NaN()
	}
	for i, volume := range volumes {
		bid[i], ask[i], bidVol[i], askVol[i] = 100, 200, volume, volume
	}
	return series.New(int64(exampleNow)-(n-1)*300, 300, bid, ask, bidVol, askVol)
}

// One bucket holds exactly 30% of this market's total volume: 30 of 100
// units per side. The concentration gate allows its stated boundary.
func TestVolumeConcentrationAllowsThirtyPercentInOneBucket(t *testing.T) {
	s := exampleMarketVolumes(map[int]float64{284: 30, 285: 25, 286: 25, 287: 20})
	got := checkNamed(t, evaluateExample(s, s.To1h(), nil, 1), "volume_concentration")
	if !got.Passed {
		t.Errorf("one bucket holding 30%% of volume: volume_concentration passed %v, want true (%s)", got.Passed, got.Detail)
	}
}
