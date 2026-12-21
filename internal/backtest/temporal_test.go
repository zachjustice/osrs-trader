package backtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// The temporal fixture decides every 30 minutes from 24h to 43.5h of the
// clock fixture and counts outcomes through 46h, under zero-delay
// revisits at the 60-minute tier (half-hour buy and sell windows), so every
// label spans an hour. Blocks: one train block, eight two-hour development
// blocks and one held-out block.
const temporalStart = clockBase + 24*3600

const temporalCutoff = clockBase + 46*3600

func temporalBlocksJSON() string {
	h := func(hours int64) int64 { return clockBase + hours*3600 }
	parts := []string{fmt.Sprintf(`{"name": "train", "role": "train", "start_ts": %d, "end_ts": %d}`, h(24), h(26))}
	for k := int64(0); k < 8; k++ {
		parts = append(parts, fmt.Sprintf(`{"name": "dev-%d", "role": "development", "start_ts": %d, "end_ts": %d}`,
			k+1, h(26+2*k), h(28+2*k)))
	}
	parts = append(parts, fmt.Sprintf(`{"name": "held-out", "role": "held-out", "start_ts": %d, "end_ts": %d}`, h(42), h(46)))
	return "[" + strings.Join(parts, ", ") + "]"
}

// temporalManifestJSON is the temporal fixture's manifest; temporalExtra
// is spliced into its temporal declaration and armExtra into the variant.
func temporalManifestJSON(temporalExtra, armExtra string) string {
	return fmt.Sprintf(`{
		"manifest_version": 1, "seed": 546, "treatment": "experiment",
		"replays": ["db-top-volume"], "top_n": 3,
		"clock": {"start_ts": %d, "step_seconds": 1800, "count": 40, "cutoff_ts": %d},
		"execution": {"revisit": {"policy": "zero-delay"}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"temporal": {"blocks": %s, "state_protocol": "reset", "resample": {"iterations": 500}%s},
		"control": {"name": "control", "horizon_minutes": 60, "fit_blocks": ["train"]},
		"variant": {"name": "relative-touch", "horizon_minutes": 60, "experiment": "relative-touch"%s}
	}`, temporalStart, temporalCutoff, temporalBlocksJSON(), temporalExtra, armExtra)
}

func mustParseManifest(t *testing.T, raw string) Manifest {
	t.Helper()
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	return *m
}

// TestTemporalRefusesFitsAndLabelsCrossingTheBoundary: an arm fitted on a
// development or held-out block, blocks out of role order, an embargo
// narrower than the widest label span and a block no longer than the
// embargo are each refused; a decision whose label would cross its block's
// end is excluded, and the embargo follows the widest arm's label span.
func TestTemporalRefusesFitsAndLabelsCrossingTheBoundary(t *testing.T) {
	boundary := fmt.Sprint(clockBase + 26*3600)
	for raw, want := range map[string]string{
		temporalManifestJSON("", `, "fit_blocks": ["held-out"]`):                                                   "the relative-touch arm fits on held-out block \"held-out\", whose labels lie past the validation boundary at " + boundary,
		temporalManifestJSON("", `, "fit_blocks": ["dev-3"]`):                                                      "fits on development block \"dev-3\"",
		temporalManifestJSON("", `, "fit_blocks": ["later"]`):                                                      `fits on block "later", which is not declared`,
		strings.Replace(temporalManifestJSON("", ""), `"role": "train"`, `"role": "held-out"`, 1):                  `block "dev-1" (development) follows block "train" (held-out)`,
		strings.Replace(temporalManifestJSON("", ""), `"state_protocol": "reset"`, `"state_protocol": "carry"`, 1): "carry and warm-up protocols are not implemented",
	} {
		if _, err := ParseManifest([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseManifest: %v\nwant %q", err, want)
		}
	}
	if _, err := ParseManifest([]byte(compareManifestJSONWithFit())); err == nil || !strings.Contains(err.Error(), "declares no temporal blocks") {
		t.Errorf("fit blocks without temporal blocks: %v", err)
	}

	cfg := testCfg(t, t.TempDir()+"/absent.db")
	m := mustParseManifest(t, temporalManifestJSON(`, "embargo_seconds": 3599`, ""))
	if _, err := Compare(context.Background(), cfg, m); err == nil ||
		!strings.Contains(err.Error(), "embargo_seconds 3599 is narrower than the widest outcome-label span, 3600s for arm control (buy window 1800s + sell window 1800s + revisit lags 0s)") {
		t.Errorf("a narrow embargo: %v", err)
	}

	// An arm-level execution with a liquidation and an arm-level clock with
	// a cutoff short of the blocks are judged on the resolved terms, which
	// the manifest-level fields do not describe.
	liqExec := fmt.Sprintf(`"execution": {"revisit": {"policy": "zero-delay"}, "holding_mark": "bid", "replay_fill_rate": 0.1, "liquidation": {"at_ts": %d, "window_seconds": 3600}}`, clockBase+30*3600)
	shortClock := fmt.Sprintf(`"clock": {"start_ts": %d, "step_seconds": 1800, "count": 40, "cutoff_ts": %d}`, temporalStart, clockBase+44*3600)
	for name, c := range map[string]struct{ ctl, variant, want string }{
		"liquidation on both arms": {liqExec, liqExec, "cannot be combined with a liquidation"},
		"cutoff on both arms":      {shortClock, shortClock, "after the accounting cutoff"},
	} {
		raw := strings.Replace(temporalManifestJSON("", ", "+c.variant), `"fit_blocks": ["train"]`, `"fit_blocks": ["train"], `+c.ctl, 1)
		am, err := ParseManifest([]byte(raw))
		if err != nil {
			t.Errorf("%s: ParseManifest: %v", name, err)
			continue
		}
		if _, err := Compare(context.Background(), testCfg(t, t.TempDir()+"/absent.db"), *am); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Compare = %v, want %q", name, err, c.want)
		}
	}

	// Manual revisits every 30 minutes add a cancel lag and a collection on
	// each side: 1800+1800 + 4*1800.
	spans := []ArmLabelSpan{
		labelSpanSeconds("control", Profile{BuyWindowHours: 0.5, SellWindowHours: 0.5},
			ManifestExecution{Revisit: ManifestRevisit{Policy: RevisitManual, EverySeconds: 1800}}),
		labelSpanSeconds("long", Profile{BuyWindowHours: 2, SellWindowHours: 2},
			ManifestExecution{Revisit: ManifestRevisit{Policy: RevisitZeroDelay}}),
	}
	if spans[0].Seconds != 10_800 || spans[0].RevisitLagsSeconds != 7200 || spans[1].Seconds != 14_400 {
		t.Fatalf("label spans = %+v, want 10800s and 14400s", spans)
	}
	decl := TemporalDeclaration{Blocks: []TemporalBlock{
		{Name: "train", Role: BlockTrain, StartTS: 0, EndTS: 20_000},
		{Name: "dev", Role: BlockDevelopment, StartTS: 20_000, EndTS: 40_000},
	}}
	resolved, blocks, err := resolveTemporal(decl, spans, []int64{0, 3600, 5600, 5601, 19_999, 20_000, 25_600, 25_601})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.EmbargoSeconds != 14_400 || resolved.Resample != (ResampleDeclaration{DefaultResampleIterations, DefaultResampleConfidence}) {
		t.Errorf("resolved = %+v, want the widest span's embargo and the default resampling", resolved)
	}
	// A label from 5601 would resolve at 20001, past the train block's end.
	if !reflect.DeepEqual(blocks[0].decisions, []int64{0, 3600, 5600}) || !reflect.DeepEqual(blocks[0].embargoed, []int64{5601, 19_999}) ||
		!reflect.DeepEqual(blocks[1].decisions, []int64{20_000, 25_600}) || !reflect.DeepEqual(blocks[1].embargoed, []int64{25_601}) {
		t.Errorf("blocks = %+v", blocks)
	}
	decl.Blocks[1].EndTS = 34_400
	if _, _, err := resolveTemporal(decl, spans, nil); err == nil ||
		!strings.Contains(err.Error(), `block "dev" spans 14400s, no longer than the 14400s embargo`) {
		t.Errorf("a block no longer than the embargo: %v", err)
	}
}

// compareManifestJSONWithFit is the plain comparison with a fit declared
// and no temporal blocks.
func compareManifestJSONWithFit() string {
	return `{
		"manifest_version": 1, "seed": 545, "treatment": "experiment",
		"replays": ["db-top-volume"], "top_n": 3,
		"clock": {"decisions": [6724800], "cutoff_ts": 6737400},
		"execution": {"revisit": {"policy": "zero-delay"}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"control": {"name": "control", "horizon_minutes": 60, "fit_blocks": ["train"]},
		"variant": {"name": "variant", "horizon_minutes": 60}
	}`
}

// TestPooledDifferenceUsesAggregateRatios: a role's difference is between
// each arm's sold profit summed over blocks and its occupied Slot-hours
// summed over blocks, by hand -- not a mean of the blocks' rates.
func TestPooledDifferenceUsesAggregateRatios(t *testing.T) {
	pairs := []blockPair{
		{control: Economics{SoldProfitGP: 1_000, OccupiedSlotHours: 2, CapitalGPHours: 10, ValuationInclusiveProfitGP: f64(900)},
			variant: Economics{SoldProfitGP: 3_000, OccupiedSlotHours: 4, CapitalGPHours: 30, ValuationInclusiveProfitGP: f64(3_100)}},
		{control: Economics{SoldProfitGP: 5_000, OccupiedSlotHours: 8, CapitalGPHours: 50, ValuationInclusiveProfitGP: f64(5_000)},
			variant: Economics{SoldProfitGP: 1_000, OccupiedSlotHours: 1, CapitalGPHours: 5, ValuationInclusiveProfitGP: f64(1_000)}},
	}
	// By hand: control 6,000/10 = 600 gp/slot-hr and variant 4,000/5 = 800,
	// so +200. The mean of the blocks' differences, (750-500 + 1000-625)/2,
	// would be 312.5.
	c, v := poolEconomics(pairs, 0), poolEconomics(pairs, 1)
	want := PooledDifference{SoldProfitGP: -2_000, ValuationInclusiveProfitGP: f64(-1_800), OccupiedSlotHours: -5,
		CapitalGPHours: -25, RealizedGPPerSlotHour: f64(200)}
	if got := pooledDifference(c, v); !reflect.DeepEqual(got, want) {
		t.Errorf("pooled difference = %+v\nwant %+v", got, want)
	}
	if *c.RealizedGPPerSlotHour != 600 || *v.RealizedGPPerSlotHour != 800 {
		t.Errorf("pooled rates %v and %v, want 600 and 800", *c.RealizedGPPerSlotHour, *v.RealizedGPPerSlotHour)
	}

	pairs[1].variant.ValuationInclusiveProfitGP = nil
	pairs[0].variant.OccupiedSlotHours, pairs[1].variant.OccupiedSlotHours = 0, 0
	if got := pooledDifference(poolEconomics(pairs, 0), poolEconomics(pairs, 1)); got.ValuationInclusiveProfitGP != nil || got.RealizedGPPerSlotHour != nil {
		t.Errorf("an unknown block valuation and no occupancy gave %+v, want both unavailable", got)
	}
}

// TestBlockBootstrap: fewer than MinResampleBlocks blocks report
// insufficient evidence and no interval; enough blocks give an interval a
// seed reproduces, drawn over whole blocks' totals.
func TestBlockBootstrap(t *testing.T) {
	r := ResampleDeclaration{Iterations: 1000, Confidence: 0.9}
	pairs := make([]blockPair, MinResampleBlocks)
	for i := range pairs {
		pairs[i] = blockPair{control: Economics{SoldProfitGP: 1000, OccupiedSlotHours: 2},
			variant: Economics{SoldProfitGP: float64(500 + 300*i), OccupiedSlotHours: float64(1 + i%3)}}
	}
	few := blockBootstrap(pairs[:MinResampleBlocks-1], 7, "s", r)
	if few.Insufficient != fmt.Sprintf("%d blocks with counted decisions; a dependence-aware interval needs at least %d paired blocks", MinResampleBlocks-1, MinResampleBlocks) ||
		few.SoldProfitGP != nil || few.RealizedGPPerSlotHour != nil {
		t.Errorf("too few blocks = %+v, want insufficient evidence and no interval", few)
	}

	a, b := blockBootstrap(pairs, 7, "s", r), blockBootstrap(pairs, 7, "s", r)
	if !reflect.DeepEqual(a, b) || a.SoldProfitGP == nil || a.RealizedGPPerSlotHour == nil || a.Insufficient != "" {
		t.Fatalf("one seed gave %+v and %+v, want one interval", a, b)
	}
	if other := blockBootstrap(pairs, 8, "s", r); reflect.DeepEqual(other.SoldProfitGP, a.SoldProfitGP) {
		t.Errorf("another seed reproduced the interval %+v", a.SoldProfitGP)
	}
	if other := blockBootstrap(pairs, 7, "t", r); reflect.DeepEqual(other.SoldProfitGP, a.SoldProfitGP) {
		t.Errorf("another stream reproduced the interval %+v", a.SoldProfitGP)
	}
	// The point estimate, the sum of the blocks' differences, is
	// 12,400 - 8,000 = 4,400; every resample sums eight whole blocks, so the
	// bounds lie between eight copies of the smallest and of the largest
	// block difference, -500 and 1,600.
	if lo, hi := a.SoldProfitGP.Lower, a.SoldProfitGP.Upper; !(lo <= 4400 && 4400 <= hi && lo >= 8*-500 && hi <= 8*1600 && lo < hi) {
		t.Errorf("sold profit interval [%v, %v] is not of whole-block totals around 4,400", lo, hi)
	}

	// Identical blocks have only one resample: the interval is the point.
	same := make([]blockPair, MinResampleBlocks)
	for i := range same {
		same[i] = blockPair{control: Economics{SoldProfitGP: 100, OccupiedSlotHours: 1}, variant: Economics{SoldProfitGP: 250, OccupiedSlotHours: 1}}
	}
	if got := blockBootstrap(same, 1, "s", r); *got.SoldProfitGP != (Interval{1200, 1200}) || *got.RealizedGPPerSlotHour != (Interval{150, 150}) {
		t.Errorf("identical blocks gave %+v and %+v", got.SoldProfitGP, got.RealizedGPPerSlotHour)
	}

	// A variant that occupies a Slot in one block only leaves most
	// resamples without a rate, so the rate interval is withheld.
	for i := range same {
		same[i].variant.OccupiedSlotHours = 0
	}
	same[0].variant.OccupiedSlotHours = 1
	got := blockBootstrap(same, 1, "s", r)
	if got.RealizedGPPerSlotHour != nil || got.UnavailableResamples < 300 || !strings.Contains(got.RateUnavailable, "drew no occupied Slot-hours for an arm") ||
		got.SoldProfitGP == nil {
		t.Errorf("mostly unoccupied resamples = %+v, want the rate withheld and the profit interval kept", got)
	}
}

// TestCompareTemporalReplaysWholePairedBlocks: every block with counted
// decisions is the pair replayed from the declared Personal context
// through the block's end, embargoed decisions excluded; the development
// role pools its eight blocks with a seeded interval and an item
// concentration sensitivity; the single held-out block reports
// insufficient evidence; and the pinned manifest reruns byte-identically.
func TestCompareTemporalReplaysWholePairedBlocks(t *testing.T) {
	path := seedClockStoreHours(t, 48, nil)
	serveClockMapping(t)
	cfg := testCfg(t, path)
	cfg.MinProfitPerSlot = 100
	cfg.MinNetMargin = 0
	m := mustParseManifest(t, temporalManifestJSON("", ""))
	c, raw := mustCompare(t, cfg, m)

	tc := c.Temporal
	if tc == nil || tc.EmbargoSeconds != 3600 || tc.StateProtocol != StateReset || tc.MinBlocks != MinResampleBlocks || len(tc.Replays) != 1 {
		t.Fatalf("temporal = %+v", tc)
	}
	tr := tc.Replays[0]
	if len(tr.Blocks) != 10 {
		t.Fatalf("%d blocks, want 10", len(tr.Blocks))
	}
	tier, err := cfg.TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	var devPairs []blockPair
	occupied := false
	for i, b := range tr.Blocks {
		wantDecisions := []int64{b.StartTS, b.StartTS + 1800, b.StartTS + 3600}
		wantEmbargoed := []int64{b.StartTS + 5400}
		if b.Name == "held-out" {
			wantDecisions, wantEmbargoed = []int64{b.StartTS, b.StartTS + 1800, b.StartTS + 3600, b.StartTS + 5400}, []int64{}
		}
		if !reflect.DeepEqual(b.Decisions, wantDecisions) || !reflect.DeepEqual(b.Embargoed, wantEmbargoed) {
			t.Errorf("block %s decides at %v, embargoes %v; want %v and %v", b.Name, b.Decisions, b.Embargoed, wantDecisions, wantEmbargoed)
		}
		if b.Control == nil || b.Variant == nil || b.Difference == nil {
			t.Fatalf("block %s has no replay", b.Name)
		}
		// State protocol reset: each arm is the direct replay of the block's
		// decisions from the declared context, accounted to the block's end.
		for _, arm := range []struct {
			out *ArmOutcome
			exp string
		}{{b.Control, ""}, {b.Variant, "relative-touch"}} {
			opts := Options{Source: SourceDB, Universe: UniverseTopVolume, TopN: 3,
				Schedule: &Schedule{Decisions: b.Decisions, CutoffTS: b.EndTS}, HoldingMark: MarkBid, ReplayFillRate: 0.1,
				Personal: &m.Personal, RankByScore: true}
			opts.Experiment, _ = evaluate.ParseExperiment(arm.exp)
			direct, err := Run(context.Background(), tier, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(arm.out.Economics, direct.Economics) {
				t.Errorf("block %s arm %s is not the block replayed from the declared context:\n%+v\n%+v", b.Name, arm.out.Name, arm.out.Economics, direct.Economics)
			}
			occupied = occupied || direct.Economics.OccupiedSlotHours > 0
		}
		if want := pairedDifference(b.Control.Economics, b.Variant.Economics); !reflect.DeepEqual(*b.Difference, want) {
			t.Errorf("block %s difference = %+v, want %+v", b.Name, *b.Difference, want)
		}
		if i >= 1 && i <= 8 {
			devPairs = append(devPairs, blockPair{control: b.Control.Economics, variant: b.Variant.Economics})
		}
	}
	if !occupied {
		t.Fatal("no block occupied a Slot, so the fixture resamples nothing")
	}

	if len(tr.Summaries) != 2 || tr.Summaries[0].Role != BlockDevelopment || tr.Summaries[1].Role != BlockHeldOut {
		t.Fatalf("summaries = %+v, want development then held-out", tr.Summaries)
	}
	dev, held := tr.Summaries[0], tr.Summaries[1]
	if len(dev.Blocks) != 8 || !reflect.DeepEqual(dev.Difference, pooledDifference(poolEconomics(devPairs, 0), poolEconomics(devPairs, 1))) {
		t.Errorf("development pooled %v to %+v", dev.Blocks, dev.Difference)
	}
	if s := dev.Sampling; s.Insufficient != "" || s.SoldProfitGP == nil || s.Blocks != 8 || s.Iterations != 500 || s.Seed != 546 ||
		!reflect.DeepEqual(s, blockBootstrap(devPairs, 546, "db-top-volume/development", ResampleDeclaration{500, DefaultResampleConfidence})) {
		t.Errorf("development sampling = %+v, want the seeded bootstrap of its eight blocks", s)
	}
	if s := held.Sampling; !strings.Contains(s.Insufficient, "1 blocks with counted decisions") || s.SoldProfitGP != nil || s.RealizedGPPerSlotHour != nil {
		t.Errorf("held-out sampling = %+v, want insufficient evidence", s)
	}
	// The concentration sensitivity replays both arms on every development
	// block with the top item removed from the market.
	k := dev.Concentration
	if k.Note != ConcentrationNote || k.Without == nil || k.TopItemID < 1 || k.TopItemID > 3 || k.Share <= 0 || k.Share > 1 || k.ContributionGP == 0 {
		t.Fatalf("development concentration = %+v, want one of the fixture's items", k)
	}
	var without []blockPair
	for _, b := range tr.Blocks[1:9] {
		var pair [2]Economics
		for i, exp := range []string{"", "relative-touch"} {
			opts := Options{Source: SourceDB, Universe: UniverseTopVolume, TopN: 3,
				Schedule: &Schedule{Decisions: b.Decisions, CutoffTS: b.EndTS}, HoldingMark: MarkBid, ReplayFillRate: 0.1,
				Personal: &m.Personal, RankByScore: true, ExcludeItemIDs: []int64{k.TopItemID}}
			opts.Experiment, _ = evaluate.ParseExperiment(exp)
			res, err := Run(context.Background(), tier, opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range res.Items {
				if it.ItemID == k.TopItemID {
					t.Fatalf("block %s traded the excluded item %d", b.Name, k.TopItemID)
				}
			}
			pair[i] = res.Economics
		}
		without = append(without, blockPair{control: pair[0], variant: pair[1]})
	}
	if want := pooledDifference(poolEconomics(without, 0), poolEconomics(without, 1)); !reflect.DeepEqual(*k.Without, want) {
		t.Errorf("without item %d = %+v, want %+v", k.TopItemID, *k.Without, want)
	}
	if reflect.DeepEqual(*k.Without, dev.Difference) {
		t.Errorf("removing item %d left the pooled difference unchanged, so the sensitivity tests nothing", k.TopItemID)
	}

	_, again := mustCompare(t, cfg, m)
	if !bytes.Equal(raw, again) {
		t.Fatal("the same temporal manifest gave different results")
	}
	pinnedRaw, err := json.Marshal(c.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	pinned := mustParseManifest(t, string(pinnedRaw))
	if pinned.Temporal == nil || pinned.Temporal.EmbargoSeconds != 3600 || pinned.Temporal.Resample.Confidence != DefaultResampleConfidence ||
		!reflect.DeepEqual(pinned.Control.FitBlocks, []string{"train"}) {
		t.Errorf("pinned temporal = %+v, control fit %v", pinned.Temporal, pinned.Control.FitBlocks)
	}
	if _, fromPinned := mustCompare(t, cfg, pinned); !bytes.Equal(raw, fromPinned) {
		t.Error("the pinned temporal manifest gave different results")
	}
}
