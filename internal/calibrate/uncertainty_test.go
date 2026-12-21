package calibrate

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func dayMs(day int64) int64 { return day * 86400 * 1000 }

func exactOffer(item, day int64, touched, total, filled float64) sampledOffer {
	o := observation{itemID: item, day: day, touchedV: touched, qtyTotal: total, qtyFilled: filled}
	return sampledOffer{bound: exactBound(o), exact: true, atMs: dayMs(day)}
}

func boundedOffer(item, day int64, touched, total, low, high float64) sampledOffer {
	o := observation{itemID: item, day: day, touchedV: touched, qtyTotal: total, qtyFilled: low}
	return sampledOffer{bound: boundedObservation{observation: o, qtyLow: low, qtyHigh: high}, atMs: dayMs(day)}
}

func sampling(t *testing.T, e Estimate, scheme string) ClusterBootstrap {
	t.Helper()
	for _, b := range e.Sampling {
		if b.Scheme == scheme {
			return b
		}
	}
	t.Fatalf("no %s sampling in %+v", scheme, e.Sampling)
	return ClusterBootstrap{}
}

// TestRepeatedServedPollsAreOneExposure: three polls of one Market snapshot
// are one Exposure however many Decisions accept it, while each Decision
// stays distinct. Recommendations that are not served have no snapshot
// identity, so each is its own Exposure.
func TestRepeatedServedPollsAreOneExposure(t *testing.T) {
	snapshot := int64(1_700_000_000_000)
	served := journal.SemanticsServedRecommendation
	var recs []journal.Recommendation
	var sugs []journal.Suggestion
	for id := int64(1); id <= 3; id++ {
		recs = append(recs, journal.Recommendation{RecommendationID: id, CreatedAtMs: snapshot + id*5_000,
			ScoreGeneratedAtMs: &snapshot, Semantics: served, Config: map[string]any{"horizon_hours": 2.0}})
		sugs = append(sugs, journal.Suggestion{RecommendationID: id, ItemID: 501, HorizonHours: 2})
	}
	for id := int64(4); id <= 5; id++ {
		recs = append(recs, journal.Recommendation{RecommendationID: id, CreatedAtMs: snapshot, Semantics: 7,
			Config: map[string]any{"horizon_hours": 2.0}})
	}
	accept := func(row, rec int64, offer string) journal.Decision {
		return journal.Decision{RowID: row, RecommendationID: rec, ItemID: 501, Action: "accept", OfferUUID: &offer}
	}
	links := linkSuggestions([]journal.Decision{
		accept(1, 1, "a"), accept(2, 3, "b"), accept(3, 4, "c"), accept(4, 5, "d"),
	}, recs, sugs)
	offer := func(uuid string) sampledOffer {
		l := links[uuid]
		s := exactOffer(501, 0, 100, 100, 50)
		s.link = &l
		return s
	}

	one := estimate([]sampledOffer{offer("a")})
	if one.Exposures != 1 || one.Decisions != 1 {
		t.Errorf("one Decision on a served snapshot: exposures=%d decisions=%d, want 1/1", one.Exposures, one.Decisions)
	}
	two := estimate([]sampledOffer{offer("a"), offer("b")})
	if two.Exposures != 1 || two.Decisions != 2 {
		t.Errorf("two Decisions on one served snapshot: exposures=%d decisions=%d, want 1/2", two.Exposures, two.Decisions)
	}
	if links["a"].exposureAtMs != snapshot || links["b"].exposureAtMs != snapshot {
		t.Errorf("served exposure times = %d/%d, want the snapshot %d", links["a"].exposureAtMs, links["b"].exposureAtMs, snapshot)
	}
	unserved := estimate([]sampledOffer{offer("c"), offer("d")})
	if unserved.Exposures != 2 || unserved.Decisions != 2 {
		t.Errorf("two unserved Recommendations: exposures=%d decisions=%d, want 2/2", unserved.Exposures, unserved.Decisions)
	}
	unlinked := estimate([]sampledOffer{exactOffer(501, 0, 100, 100, 50)})
	if unlinked.Exposures != 0 || unlinked.Decisions != 0 || unlinked.Unlinked != 1 {
		t.Errorf("unlinked Offer: %+v, want no Exposure or Decision and one unlinked", unlinked)
	}
}

// TestEstimatesLabelEverySemanticsAndTier: the pooled estimate names every
// context it pools, and each context also has its own estimate.
func TestEstimatesLabelEverySemanticsAndTier(t *testing.T) {
	a := RecommendationContext{Linked: true, Semantics: 7, TierMinutes: 240}
	b := RecommendationContext{Linked: true, Semantics: 8, TierMinutes: 240}
	c := RecommendationContext{Linked: true, Semantics: 7, TierMinutes: 60}
	var offers []sampledOffer
	for i, ctx := range []RecommendationContext{a, b, b, c, {}} {
		s := exactOffer(501, int64(i), 100, 100, 50)
		if ctx.Linked {
			s.link = &suggestionLink{context: ctx, decision: int64(i)}
		}
		offers = append(offers, s)
	}
	got := buildEstimates(offers)
	if len(got) != 5 || !got[0].Pooled || got[0].Offers != 5 || len(got[0].Contexts) != 4 {
		t.Fatalf("estimates = %+v, want a pooled estimate over 4 contexts then one per context", got)
	}
	total := 0
	for _, e := range got[1:] {
		if e.Pooled || len(e.Contexts) != 1 || e.Contexts[0].Offers != e.Offers {
			t.Errorf("per-context estimate %+v must hold exactly one labelled context", e)
		}
		total += e.Offers
	}
	if total != 5 || got[2].Contexts[0] != (RecommendationContext{Linked: true, Semantics: 7, TierMinutes: 240, Offers: 1}) ||
		got[3].Contexts[0].Semantics != 8 || got[3].Offers != 2 || got[4].Contexts[0].Linked {
		t.Errorf("per-context estimates = %+v", got[1:])
	}
}

// TestCensoringBoundsAreSeparateFromClusteredSampling: with half the Offers
// bounded only by 0..full, the identified interval is wide however many
// clusters there are, while resampling many similar item-day clusters barely
// moves either endpoint. Twenty days fill only three weekly blocks, too few
// to resample.
func TestCensoringBoundsAreSeparateFromClusteredSampling(t *testing.T) {
	var offers []sampledOffer
	for day := int64(0); day < 20; day++ {
		filled := 40.0
		if day%2 == 1 {
			filled = 60
		}
		offers = append(offers, exactOffer(501, day, 100, 100, filled), boundedOffer(501, day, 100, 100, 0, 100))
	}
	e := estimate(offers)
	if e.Censoring == nil || e.Censoring.High-e.Censoring.Low < 0.45 {
		t.Fatalf("censoring bounds = %v, want about 0.25..0.75", e.Censoring)
	}
	itemDay := sampling(t, e, ClusterItemDay)
	if itemDay.Unsupported != "" || itemDay.Clusters != 20 || itemDay.Replicates != bootstrapReplicates || itemDay.Failed != 0 {
		t.Fatalf("item-day sampling = %+v, want 1000 supported replicates over 20 clusters", itemDay)
	}
	for name, iv := range map[string]*Interval{"lower": itemDay.Lower, "upper": itemDay.Upper} {
		if iv == nil || iv.High-iv.Low > 0.1 {
			t.Errorf("%s endpoint sampling interval = %v, want narrow next to censoring %v", name, iv, e.Censoring)
		}
	}
	if !(itemDay.Lower.Low <= e.Censoring.Low && e.Censoring.Low <= itemDay.Lower.High) ||
		!(itemDay.Upper.Low <= e.Censoring.High && e.Censoring.High <= itemDay.Upper.High) {
		t.Errorf("sampling intervals %v/%v should cover the censoring endpoints %v", itemDay.Lower, itemDay.Upper, e.Censoring)
	}
	block := sampling(t, e, ClusterTimeBlock)
	if block.Clusters != 3 || block.Unsupported != UnsupportedTooFewClusters || block.Lower != nil || block.Upper != nil {
		t.Errorf("weekly sampling = %+v, want 3 clusters reported unsupported without an interval", block)
	}
}

// TestTooFewClustersIsUnsupported: three item-days keep their censoring
// bounds but report no sampling interval and draw no replicates.
func TestTooFewClustersIsUnsupported(t *testing.T) {
	var offers []sampledOffer
	for day := int64(0); day < 3; day++ {
		for range 20 {
			offers = append(offers, exactOffer(501, day, 100, 100, 50))
		}
	}
	e := estimate(offers)
	if e.Censoring == nil {
		t.Fatal("censoring bounds missing")
	}
	for _, b := range e.Sampling {
		if b.Unsupported != UnsupportedTooFewClusters || b.Replicates != 0 || b.Lower != nil || b.Upper != nil {
			t.Errorf("%s sampling = %+v, want unsupported for too few clusters", b.Scheme, b)
		}
	}
}

// TestFailedAndNoRootResamplesAreCounted: clusters whose fills outrun any
// capture rate make some resamples rootless. They are counted; when they are
// most resamples the estimate is unsupported.
func TestFailedAndNoRootResamplesAreCounted(t *testing.T) {
	ledger := func(outrun int) []sampledOffer {
		var offers []sampledOffer
		for day := int64(0); day < 10; day++ {
			if day < int64(outrun) {
				offers = append(offers, exactOffer(501, day, 1, 100, 100))
			} else {
				offers = append(offers, exactOffer(501, day, 1000, 10, 0))
			}
		}
		return offers
	}
	some := sampling(t, estimate(ledger(4)), ClusterItemDay)
	if some.Unsupported != "" || some.NoRoot == 0 || some.Failed != some.NoRoot || some.Replicates != bootstrapReplicates {
		t.Errorf("4 of 10 outrunning clusters: %+v, want supported with counted no-root failures", some)
	}
	most := sampling(t, estimate(ledger(8)), ClusterItemDay)
	if most.Unsupported != UnsupportedFailedResamples || most.Failed < bootstrapReplicates/2 || most.Lower != nil {
		t.Errorf("8 of 10 outrunning clusters: %+v, want unsupported after mostly failed resamples", most)
	}
}
