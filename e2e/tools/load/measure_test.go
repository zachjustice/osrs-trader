package main

import (
	"bytes"
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

const s = time.Second

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func gateNamed(t *testing.T, gates []gate, name string) gate {
	t.Helper()
	for _, g := range gates {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("no gate %q in %+v", name, gates)
	return gate{}
}

func gateForProfile(t *testing.T, gates []gate, profile, name string) gate {
	t.Helper()
	for _, g := range gates {
		if g.Profile == profile && g.Name == name {
			return g
		}
	}
	t.Fatalf("no gate %q/%q in %+v", profile, name, gates)
	return gate{}
}

// baseline is a passing representative and resilience run: a soak whose
// one scheduler cycle and backup overlap, steady memory, and an abusive
// stream the limiter answers as documented.
func baseline() results {
	r := results{
		TickInterval: 300 * s,
		Phases: map[phase]interval{
			phaseWarmup:     {From: 0, To: 100 * s},
			phaseSoak:       {From: 100 * s, To: 700 * s},
			phaseResilience: {From: 700 * s, To: 760 * s},
			phaseRecovery:   {From: 760 * s, To: 800 * s},
		},
		PipelineMarkers: 3,
		Pipelines:       []pipeline{{Start: 50 * s, End: 52 * s}, {Start: 350 * s, End: 352 * s}, {Start: 650 * s, End: 652 * s}},
		Completions: []completion{
			{At: 55 * s, StartedAt: 50 * s, CompletedAt: 55 * s, Scheduler: "ok"},
			{At: 356 * s, StartedAt: 350 * s, CompletedAt: 355 * s, Scheduler: "ok"},
			{At: 655 * s, StartedAt: 650 * s, CompletedAt: 655 * s, Scheduler: "ok"},
		},
		HealthPolls:  map[string]int{"ok": 400},
		Backup:       &backupRun{Start: 349 * s, End: 360 * s},
		Integrity:    "ok",
		RSS:          []rssSample{{At: 90 * s, KiB: 100_000}, {At: 101 * s, KiB: 200_000}, {At: 690 * s, KiB: 210_000}, {At: 750 * s, KiB: 220_000}},
		RSSAvailable: true,
		// 15 refills by 10.2 s at 90 per minute.
		QuoteProbe: &quoteProbe{BurstAdmitted: 30, BurstRefusedAt: ms(100), RetryAfter: "1", RefillAdmitted: 15, RefillRefusedAt: ms(10_200), IntendedStatus: 200},
	}
	add := func(at time.Duration, p phase, k kind, src source, status int, latency time.Duration) {
		r.Samples = append(r.Samples, sample{At: at, Phase: p, Kind: k, Source: src, Status: status, Latency: latency, Account: 0})
	}
	for at := 100 * s; at < 700*s; at += s {
		latency := ms(40)
		if at >= 350*s && at <= 360*s {
			latency = ms(600) // contention while the cycle and backup run
		}
		add(at, phaseSoak, kindLastBuy, sourceTopUp, 200, latency)
	}
	for at := 760 * s; at < 800*s; at += s {
		add(at, phaseRecovery, kindQuote, sourceQuoteCache, 200, ms(30))
	}
	// The first burst spends the allowance and proves a documented refusal.
	for i := 0; i < 30; i++ {
		status, retry := 200, ""
		if i >= 24 {
			status, retry = 429, "1"
		}
		r.Samples = append(r.Samples, sample{At: 700 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: status, RetryAfter: retry, Latency: ms(50)})
	}
	// One request per second thereafter follows the 1/s refill.
	for at := 701 * s; at < 760*s; at += s {
		add(at, phaseResilience, kindRecommend, sourceAbusive, 200, ms(50))
	}
	add(720*s, phaseResilience, kindQuote, sourceQuoteCache, 200, ms(5))
	return r
}

func TestPercentileIsNearestRank(t *testing.T) {
	var latencies []time.Duration
	for i := 1; i <= 100; i++ {
		latencies = append(latencies, ms(i))
	}
	if got := percentile(latencies, 0.95); got != ms(95) {
		t.Errorf("p95 of 1..100 ms = %v, want 95ms", got)
	}
	if got := percentile([]time.Duration{ms(7)}, 0.95); got != ms(7) {
		t.Errorf("p95 of one sample = %v", got)
	}
	if got := percentile(nil, 0.95); got != 0 {
		t.Errorf("p95 of nothing = %v", got)
	}
}

func TestBaselinePassesEveryGate(t *testing.T) {
	rep := evaluate(withEveryEndpoint(baseline()))
	for _, g := range rep.Gates {
		if g.Verdict != verdictPass {
			t.Errorf("gate %s/%s = %s (%s)", g.Profile, g.Name, g.Verdict, g.Observed)
		}
	}
	if len(rep.NotTaken) != 0 {
		t.Errorf("not taken = %v", rep.NotTaken)
	}
}

// withEveryEndpoint gives the soak and recovery a fast, measured request
// count on every endpoint, so each latency gate has a verdict.
func withEveryEndpoint(r results) results {
	for _, p := range []phase{phaseSoak, phaseRecovery} {
		iv := r.Phases[p]
		for _, e := range endpoints {
			for i := 0; i < endpointMinRequests; i++ {
				at := iv.From + time.Duration(i)*(iv.To-iv.From)/endpointMinRequests
				r.Samples = append(r.Samples, sample{At: at, Phase: p, Kind: e.Kinds[0], Planned: e.Kinds[0], Source: sourceInteraction, Status: 200, Latency: ms(20)})
			}
		}
	}
	return r
}

func endpointGate(t *testing.T, rep report, p phase, path string) gate {
	t.Helper()
	return gateNamed(t, rep.Gates, endpointGateName(p, path))
}

const (
	recommendationsEndpoint   = "POST /api/characters/{character}/recommendations"
	quoteEndpoint             = "GET /api/characters/{character}/quote/{item}"
	offerObservationsEndpoint = "POST /api/characters/{character}/offer-observations"
	taxConfigEndpoint         = "GET /api/tax-config"
)

func TestEveryEndpointIsGatedInSoakAndRecovery(t *testing.T) {
	rep := evaluate(withEveryEndpoint(baseline()))
	for _, p := range []phase{phaseSoak, phaseRecovery} {
		for _, e := range endpoints {
			g := endpointGate(t, rep, p, e.Path)
			if g.Verdict != verdictPass {
				t.Errorf("%s = %s (%s)", g.Name, g.Verdict, g.Observed)
			}
			if want := fmt.Sprintf("<= %d ms", e.Budget.Milliseconds()); g.Threshold != want {
				t.Errorf("%s threshold = %q, want %q", g.Name, g.Threshold, want)
			}
		}
	}
	if g := endpointGate(t, rep, phaseRecovery, quoteEndpoint); g.Profile != profileResilience {
		t.Errorf("recovery gate in profile %s", g.Profile)
	}
	if g := endpointGate(t, rep, phaseSoak, quoteEndpoint); g.Profile != profileRepresentative {
		t.Errorf("soak gate in profile %s", g.Profile)
	}
}

func TestASlowRequestDuringASchedulerCycleFailsItsEndpoint(t *testing.T) {
	r := withEveryEndpoint(baseline())
	// The cycle runs 650 s - 655 s, apart from the backup.
	for at := 650 * s; at <= 655*s; at += s {
		r.Samples = append(r.Samples, sample{At: at, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(900)})
	}
	rep := evaluate(r)
	if g := endpointGate(t, rep, phaseSoak, quoteEndpoint); g.Verdict != verdictFail || !strings.Contains(g.Observed, "26 requests") {
		t.Errorf("quote gate = %s (%s), want FAIL over 26 requests", g.Verdict, g.Observed)
	}
	if rep.SoakOverlapP95 != ms(900) {
		t.Errorf("overlap p95 = %v, want the slow Quotes measured", rep.SoakOverlapP95)
	}
	for _, g := range rep.Gates {
		if strings.Contains(g.Name, "overlap") || strings.Contains(g.Name, "normal") {
			t.Errorf("gate %q still judges overlap apart", g.Name)
		}
	}
}

func TestRecommendationsHaveTheirOwnBudget(t *testing.T) {
	for _, c := range []struct {
		latency time.Duration
		want    verdict
	}{{ms(400), verdictPass}, {ms(501), verdictFail}} {
		r := withEveryEndpoint(baseline())
		for i := range r.Samples {
			if r.Samples[i].Phase == phaseSoak && r.Samples[i].Kind == kindRecommend {
				r.Samples[i].Latency = c.latency
			}
		}
		if g := endpointGate(t, evaluate(r), phaseSoak, recommendationsEndpoint); g.Verdict != c.want {
			t.Errorf("%v Recommendations = %s (%s), want %s", c.latency, g.Verdict, g.Observed, c.want)
		}
	}
}

func TestEvidenceAndSlotChangesAreJudgedTogether(t *testing.T) {
	r := baseline()
	// Neither kind alone reaches the minimum; together they do.
	for i := 0; i < 12; i++ {
		at := 200*s + time.Duration(i)*s
		r.Samples = append(r.Samples,
			sample{At: at, Phase: phaseSoak, Kind: kindEvidence, Source: sourceEvidence, Status: 200, Latency: ms(700)},
			sample{At: at, Phase: phaseSoak, Kind: kindSlotChange, Source: sourceInteraction, Status: 200, Latency: ms(30)})
	}
	g := endpointGate(t, evaluate(r), phaseSoak, offerObservationsEndpoint)
	if g.Verdict != verdictFail {
		t.Errorf("offer-observations = %s (%s), want the slow evidence to fail it", g.Verdict, g.Observed)
	}
	for _, want := range []string{"24 requests", "evidence 12", "slot-change 12"} {
		if !strings.Contains(g.Observed, want) {
			t.Errorf("observed %q, want %q", g.Observed, want)
		}
	}
}

func TestAnEndpointWithFewRequestsIsNotMeasured(t *testing.T) {
	r := baseline()
	for i := 0; i < endpointMinRequests-1; i++ {
		r.Samples = append(r.Samples, sample{At: 200*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(10)})
	}
	g := endpointGate(t, evaluate(r), phaseSoak, taxConfigEndpoint)
	if g.Verdict != verdictNotMeasured || g.Observed != "10.0 ms over 19 requests" {
		t.Errorf("tax-config with 19 requests = %s (%s), want NOT MEASURED with p95 and count", g.Verdict, g.Observed)
	}
}

func TestDecisionsSentAsRecommendationsAreCounted(t *testing.T) {
	r := withEveryEndpoint(baseline())
	for i := 0; i < 7; i++ {
		r.Samples = append(r.Samples, sample{At: 200*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindRecommend, Planned: kindDecision, Source: sourceInteraction, Status: 200, Latency: ms(10)})
	}
	rep := evaluate(r)
	if got := rep.DecisionsAsRecommendations[phaseSoak]; got != 7 {
		t.Errorf("soak Decisions sent as Recommendations = %d, want 7", got)
	}
	if got := rep.DecisionsPlanned[phaseSoak]; got != 7+endpointMinRequests {
		t.Errorf("soak planned Decisions = %d, want %d", got, 7+endpointMinRequests)
	}
	if got := rep.DecisionsAsRecommendations[phaseRecovery]; got != 0 {
		t.Errorf("recovery Decisions sent as Recommendations = %d, want 0", got)
	}
}

// TestOverlapLatencyIsAMeasureWithoutAVerdict: requests during a cycle or
// the backup count toward their endpoints like any other, and the overlap
// p95 only says how slow they were.
func TestOverlapLatencyIsAMeasureWithoutAVerdict(t *testing.T) {
	r := baseline()
	for i := range r.Samples {
		if r.Samples[i].Latency == ms(600) {
			r.Samples[i].Latency = 1500 * time.Millisecond
		}
	}
	rep := evaluate(r)
	if rep.SoakOverlapP95 != 1500*time.Millisecond || rep.SoakOverlapN != 18 {
		t.Errorf("overlap p95 = %v over %d, want 1.5s over 18", rep.SoakOverlapP95, rep.SoakOverlapN)
	}
	// 11 slow of 600 is under 5%.
	if g := endpointGate(t, rep, phaseSoak, "GET /api/characters/{character}/last-buy/{item}"); g.Verdict != verdictPass {
		t.Errorf("last-buy = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestNoOverlapSampleIsReportedAsNotTaken(t *testing.T) {
	r := baseline()
	r.Backup = nil
	r.Pipelines = r.Pipelines[:1]
	r.Completions = r.Completions[:1]
	rep := evaluate(r)
	if !strings.Contains(strings.Join(rep.NotTaken, "\n"), "overlap") {
		t.Errorf("not taken = %v, want the overlap p95 named", rep.NotTaken)
	}
}

func TestServerErrorsAndBusyDatabaseFailTheirGates(t *testing.T) {
	r := baseline()
	r.Samples[10].Status = 500
	r.Samples[11].Status = 0 // a transport failure is no answer at all
	r.Samples[12].Busy = true
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateNo5xx); g.Verdict != verdictFail || !strings.Contains(g.Observed, "2") {
		t.Errorf("5xx gate = %s %q", g.Verdict, g.Observed)
	}
	if g := gateNamed(t, rep.Gates, gateNoBusy); g.Verdict != verdictFail {
		t.Errorf("busy gate = %s", g.Verdict)
	}
	r = baseline()
	r.ServerBusyLines = 1
	if g := gateNamed(t, evaluate(r).Gates, gateNoBusy); g.Verdict != verdictFail {
		t.Errorf("a busy error in the server log passed: %s", g.Verdict)
	}
}

func TestIntendedRequestsMustSucceedInBothProfiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   time.Duration
		p    phase
	}{
		{"representative", 200 * s, phaseSoak},
		{"resilience warm-up", 20 * s, phaseWarmup},
		{"resilience", 720 * s, phaseResilience},
		{"recovery", 770 * s, phaseRecovery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := baseline()
			if tc.name == "resilience warm-up" {
				delete(r.Phases, phaseSoak)
			}
			r.Samples = append(r.Samples, sample{At: tc.at, Phase: tc.p, Kind: kindQuote, Source: sourceQuoteCache, Status: 422})
			profile := profileRepresentative
			if tc.p != phaseSoak {
				profile = profileResilience
			}
			if g := gateForProfile(t, evaluate(r).Gates, profile, gateIntendedSuccess); g.Verdict != verdictFail {
				t.Errorf("intended Quote answered 422: %s (%s)", g.Verdict, g.Observed)
			}
		})
	}
	r := baseline()
	r.Samples = append(r.Samples, sample{At: 725 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceIdleRecommend, Status: 429, RetryAfter: "1"})
	if g := gateForProfile(t, evaluate(r).Gates, profileResilience, gateIntendedSuccess); g.Verdict != verdictPass {
		t.Errorf("expected resilience Recommendation 429: %s (%s)", g.Verdict, g.Observed)
	}
}

func TestMemoryGatesBoundPeakAndPostWarmupGrowth(t *testing.T) {
	r := baseline()
	r.RSS[2].KiB = 230_000 // 15% above the first post-warm-up sample
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictFail {
		t.Errorf("15%% growth = %s", g.Verdict)
	}
	r = baseline()
	r.RSS[0].KiB = 600 * 1024 // the warm-up peak counts toward the ceiling
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryPeak); g.Verdict != verdictFail {
		t.Errorf("600 MiB = %s", g.Verdict)
	}
	r = baseline()
	r.RSS, r.RSSAvailable = nil, false
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateMemoryPeak); g.Verdict != verdictNotMeasured {
		t.Errorf("no RSS = %s", g.Verdict)
	}
	if !strings.Contains(strings.Join(rep.NotTaken, "\n"), "resident memory") {
		t.Errorf("not taken = %v", rep.NotTaken)
	}
}

// cycleSoak is baseline with its soak's ends inside scheduler cycles, so
// its first and last memory samples catch a cycle's lift. floor gives the
// memory between cycles at each sample time.
func cycleSoak(floor func(at time.Duration) int64) results {
	r := baseline()
	r.Pipelines = nil
	r.Completions = []completion{
		{At: 106 * s, StartedAt: 95 * s, CompletedAt: 105 * s, Scheduler: "ok"},
		{At: 406 * s, StartedAt: 395 * s, CompletedAt: 405 * s, Scheduler: "ok"},
		{At: 701 * s, StartedAt: 685 * s, CompletedAt: 700 * s, Scheduler: "ok"},
	}
	r.Backup = &backupRun{Start: 395 * s, End: 410 * s}
	busy := []interval{{95 * s, 105 * s}, {395 * s, 410 * s}, {685 * s, 700 * s}}
	r.RSS = []rssSample{{At: 90 * s, KiB: 150_000}}
	for at := 100 * s; at < 700*s; at += 10 * s {
		kib := floor(at)
		for _, b := range busy {
			// A cycle's lift outlasts it by a few seconds.
			if at >= b.From && at <= b.To+20*s {
				kib = 300_000
			}
		}
		if at == 100*s {
			kib = 200_000
		}
		r.RSS = append(r.RSS, rssSample{At: at, KiB: kib})
	}
	r.RSS = append(r.RSS, rssSample{At: 750 * s, KiB: 220_000})
	return r
}

// TestMemoryGrowthComparesSamplesOutsideCyclesAndTheBackup: the soak's
// first and last samples land in cycles, so comparing them reads +50%; the
// floor between cycles is flat, so the gate passes and names what it compared.
func TestMemoryGrowthComparesSamplesOutsideCyclesAndTheBackup(t *testing.T) {
	rep := evaluate(cycleSoak(func(time.Duration) int64 { return 150_000 }))
	g := gateNamed(t, rep.Gates, gateMemoryGrowth)
	if g.Verdict != verdictPass {
		t.Errorf("flat floor = %s (%s)", g.Verdict, g.Observed)
	}
	if want := "+0.0% (146.5 MiB at 2m20s -> 146.5 MiB at 11m20s, outside scheduler cycles and the backup)"; !strings.HasPrefix(g.Observed, want) {
		t.Errorf("observed %q, want prefix %q", g.Observed, want)
	}
	if rep.First.total() != 200_000 || rep.Last.total() != 300_000 {
		t.Errorf("first -> last = %d -> %d KiB, want 200000 -> 300000", rep.First.total(), rep.Last.total())
	}
}

// TestMemoryGrowthFailsWhenTheFloorBetweenCyclesRises: endpoints inside
// cycles read the same, but the floor rose 20%.
func TestMemoryGrowthFailsWhenTheFloorBetweenCyclesRises(t *testing.T) {
	r := cycleSoak(func(at time.Duration) int64 { return 150_000 + int64((at-100*s)/s)*50 })
	r.RSS[1].KiB = 300_000
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictFail {
		t.Errorf("rising floor = %s (%s)", g.Verdict, g.Observed)
	}
}

// TestMemoryGrowthNeedsASettledSampleAtEachEnd: a soak whose samples all
// fall in or just after a cycle or the backup, or that has only one
// settled sample, cannot say whether memory grew.
func TestMemoryGrowthNeedsASettledSampleAtEachEnd(t *testing.T) {
	r := cycleSoak(func(time.Duration) int64 { return 150_000 })
	var lifted []rssSample
	for _, m := range r.RSS {
		if m.KiB != 150_000 {
			lifted = append(lifted, m)
		}
	}
	r.RSS = lifted
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictNotMeasured {
		t.Errorf("no settled sample = %s (%s)", g.Verdict, g.Observed)
	}
	r.RSS = append(r.RSS, rssSample{At: 300 * s, KiB: 150_000})
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictNotMeasured {
		t.Errorf("one settled sample = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestMemoryGrowthIncludesSampleAtSettlingCutoff(t *testing.T) {
	r := baseline()
	r.Pipelines = nil
	r.Completions = []completion{{At: 105 * s, StartedAt: 100 * s, CompletedAt: 105 * s, Scheduler: "ok"}}
	r.Backup = nil
	r.RSS = []rssSample{{At: 135 * s, KiB: 150_000}, {At: 690 * s, KiB: 150_000}}

	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateMemoryGrowth); g.Verdict != verdictPass {
		t.Errorf("sample at settling cutoff = %s (%s)", g.Verdict, g.Observed)
	}
	if rep.GrowthFrom.At != 135*s {
		t.Errorf("growth starts at %s, want the settling cutoff", rep.GrowthFrom.At)
	}
}

func TestMemoryGrowthNeedsEligibleSamplesNearBothSoakEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		rss  []rssSample
	}{
		{
			name: "missing late sample",
			rss:  []rssSample{{At: 120 * s, KiB: 150_000}, {At: 200 * s, KiB: 150_000}},
		},
		{
			name: "missing early sample",
			rss:  []rssSample{{At: 500 * s, KiB: 150_000}, {At: 600 * s, KiB: 150_000}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := baseline()
			r.Pipelines = nil
			r.Completions = nil
			r.Backup = nil
			r.RSS = tc.rss

			rep := evaluate(r)
			if g := gateNamed(t, rep.Gates, gateMemoryGrowth); g.Verdict != verdictNotMeasured {
				t.Errorf("growth without an endpoint sample = %s (%s)", g.Verdict, g.Observed)
			}
			var got bytes.Buffer
			writeReport(&got, &runOutput{Results: r, Report: rep})
			const want = "| Soak resident plus swapped memory, compared for growth | not measured: no eligible soak sample near each end outside a scheduler cycle or the backup |"
			if !strings.Contains(got.String(), want) {
				t.Errorf("report does not contain %q:\n%s", want, got.String())
			}
		})
	}
}

func TestMemoryGrowthReportsPartialRSSFailureOverValidEndpoints(t *testing.T) {
	r := baseline()
	r.RSSAvailable = false
	r.RSSError = "could not read the server's resident set: connection reset"

	rep := evaluate(r)
	if rep.GrowthFrom.total() != 200_000 || rep.GrowthTo.total() != 210_000 {
		t.Fatalf("growth endpoints = %d -> %d KiB, want 200000 -> 210000", rep.GrowthFrom.total(), rep.GrowthTo.total())
	}
	const want = "not measured: resident memory over time unavailable: could not read the server's resident set: connection reset"
	if g := gateNamed(t, rep.Gates, gateMemoryGrowth); g.Verdict != verdictNotMeasured || g.Observed != want {
		t.Errorf("growth gate = %s (%q), want NOT MEASURED (%q)", g.Verdict, g.Observed, want)
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: rep})
	if row := "| Soak resident plus swapped memory, compared for growth | " + want + " |"; !strings.Contains(got.String(), row) {
		t.Errorf("report does not contain %q:\n%s", row, got.String())
	}
}

func TestMemoryGrowthReportsAZeroEligibleBaseline(t *testing.T) {
	r := baseline()
	r.RSS[1].KiB = 0

	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictNotMeasured || g.Observed != "not measured: no positive eligible soak baseline outside a scheduler cycle or the backup" {
		t.Errorf("growth with a zero baseline = %s (%q)", g.Verdict, g.Observed)
	}
}

// TestSetupMemoryIsReportedButNotGated: a setup sample far above the
// ceiling names its step in the report, while every memory gate still judges
// only what load did.
func TestSetupMemoryIsReportedButNotGated(t *testing.T) {
	r := baseline()
	r.RSS = append([]rssSample{
		{At: -40 * s, KiB: 150_000, Step: setupSignIn},
		{At: -20 * s, KiB: 600 * 1024, Step: setupQuotePool},
		{At: -5 * s, KiB: 250_000, Step: setupQuotePool},
	}, r.RSS...)
	rep := evaluate(r)
	if rep.SetupPeak.total() != 600*1024 || rep.SetupPeak.Step != setupQuotePool {
		t.Errorf("setup peak = %d KiB in %q, want %d in %q", rep.SetupPeak.total(), rep.SetupPeak.Step, 600*1024, setupQuotePool)
	}
	for _, name := range []string{gateMemoryPeak, gateMemoryGrowth, gateResMemory} {
		if g := gateNamed(t, rep.Gates, name); g.Verdict != verdictPass {
			t.Errorf("%s = %s (%s)", name, g.Verdict, g.Observed)
		}
	}
	if rep.Peak.total() != 210_000 {
		t.Errorf("load peak = %d KiB, want 210000", rep.Peak.total())
	}
}

// TestMemoryGatesCountSwappedMemory: a host short of memory that swaps the
// server out keeps its resident set under the ceiling, so every memory
// gate judges resident plus swapped memory and shows both parts.
func TestMemoryGatesCountSwappedMemory(t *testing.T) {
	r := baseline()
	r.RSS[1] = rssSample{At: 101 * s, KiB: 449 * 1024, SwapKiB: 193 * 1024} // the soak's first sample
	r.RSS[3] = rssSample{At: 750 * s, KiB: 449 * 1024, SwapKiB: 193 * 1024} // resilience
	rep := evaluate(r)
	for _, name := range []string{gateMemoryPeak, gateResMemory} {
		g := gateNamed(t, rep.Gates, name)
		if g.Verdict != verdictFail {
			t.Errorf("%s = %s (%s), want FAIL", name, g.Verdict, g.Observed)
		}
		if want := "642.0 MiB (449.0 MiB resident + 193.0 MiB swapped)"; g.Observed != want {
			t.Errorf("%s observed %q, want %q", name, g.Observed, want)
		}
	}

	r = baseline()
	r.RSS[2].SwapKiB = 30_000 // 20% growth, though resident memory grew 5%
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictFail {
		t.Errorf("growth by swapping = %s (%s)", g.Verdict, g.Observed)
	}
}

// TestMemoryGatesJudgeBothProcessesTogether: neither flip web nor the
// scorer alone passes 512 MiB, but their sum in one sample does, and the
// peak is the sample with the highest sum rather than either process's own.
func TestMemoryGatesJudgeBothProcessesTogether(t *testing.T) {
	mib := func(web, scorer int64) rssSample {
		return bothProcesses(processMemory{KiB: web * 1024}, processMemory{KiB: scorer * 1024})
	}
	r := baseline()
	r.RSS = []rssSample{
		withAt(mib(400, 50), 90*s, ""),   // flip web's own peak
		withAt(mib(200, 330), 101*s, ""), // the scorer mid-cycle
		withAt(mib(210, 40), 690*s, ""),
		withAt(mib(220, 300), 750*s, ""), // resilience
	}
	rep := evaluate(r)
	if rep.Peak != r.RSS[1] {
		t.Errorf("peak = %+v, want the soak's first sample", rep.Peak)
	}
	for _, name := range []string{gateMemoryPeak, gateResMemory} {
		if g := gateNamed(t, rep.Gates, name); g.Verdict != verdictFail {
			t.Errorf("%s = %s (%s), want FAIL on the sum", name, g.Verdict, g.Observed)
		}
	}
	if g := gateNamed(t, rep.Gates, gateMemoryPeak); g.Observed != "530.0 MiB (530.0 MiB resident + 0.0 MiB swapped)" {
		t.Errorf("peak observed %q, want the sum", g.Observed)
	}

	// flip web holds still while the scorer's floor rises 20%.
	r = baseline()
	r.RSS[1] = withAt(mib(150, 50), 101*s, "")
	r.RSS[2] = withAt(mib(150, 90), 690*s, "")
	if g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth); g.Verdict != verdictFail {
		t.Errorf("growth in the scorer alone = %s (%s), want FAIL", g.Verdict, g.Observed)
	}
}

// TestMemoryGatesSayWhenSwappedMemoryIsUnknown: a host that cannot report
// swapped memory is judged on resident memory alone, and says so.
func TestMemoryGatesSayWhenSwappedMemoryIsUnknown(t *testing.T) {
	r := baseline()
	for i := range r.RSS {
		r.RSS[i].SwapUnknown = true
	}
	rep := evaluate(r)
	for _, name := range []string{gateMemoryPeak, gateMemoryGrowth, gateResMemory} {
		g := gateNamed(t, rep.Gates, name)
		if g.Verdict != verdictPass || !strings.Contains(g.Observed, "swapped memory unknown, judged on resident memory alone") {
			t.Errorf("%s = %s (%s)", name, g.Verdict, g.Observed)
		}
	}
	if g := gateNamed(t, rep.Gates, gateMemoryPeak); !strings.HasPrefix(g.Observed, "205.1 MiB (205.1 MiB resident + unknown swapped)") {
		t.Errorf("peak observed %q", g.Observed)
	}
	if !strings.Contains(strings.Join(rep.NotTaken, "\n"), "swapped memory:") {
		t.Errorf("not taken = %v", rep.NotTaken)
	}

	if strings.Contains(strings.Join(evaluate(baseline()).NotTaken, "\n"), "swapped memory") {
		t.Error("a host reporting swapped memory listed it as not taken")
	}
}

func TestSchedulerCyclesMustFinishBeforeTheNextBoundary(t *testing.T) {
	r := baseline()
	// The second cycle runs past its boundary, so the ticker drops one and
	// the next completion is two intervals later.
	r.Completions[1].CompletedAt = 660 * s
	r.Completions[1].At = 660 * s
	r.Completions = r.Completions[:2]
	r.Pipelines = r.Pipelines[:2]
	if g := gateNamed(t, evaluate(r).Gates, gateCycles); g.Verdict != verdictFail {
		t.Errorf("a 310 s cycle = %s", g.Verdict)
	}
	r = baseline()
	r.Pipelines = r.Pipelines[:1]
	r.Completions[0].CompletedAt = 300 * s
	r.Completions[0].At = 300 * s
	r.Completions[1].CompletedAt = 651 * s
	r.Completions[1].At = 651 * s
	rep := evaluate(r)
	if rep.CompletionGaps[0] > time.Duration(missedBoundaryAt*float64(r.TickInterval)) {
		t.Fatalf("cache-served test gap %s already exceeds the gap allowance", rep.CompletionGaps[0])
	}
	if g := gateNamed(t, rep.Gates, gateCycles); g.Verdict != verdictFail {
		t.Errorf("a cache-served 301 s cycle = %s (%s)", g.Verdict, g.Observed)
	}
	r = baseline()
	r.HealthPolls = map[string]int{"ok": 300, "stalled": 2}
	if g := gateNamed(t, evaluate(r).Gates, gateCycles); g.Verdict != verdictFail {
		t.Errorf("a stalled scheduler = %s", g.Verdict)
	}
	r = baseline()
	r.Completions, r.HealthPolls, r.HealthError = nil, nil, "no administrator session"
	if g := gateNamed(t, evaluate(r).Gates, gateCycles); g.Verdict != verdictNotMeasured {
		t.Errorf("no health detail = %s", g.Verdict)
	}
}

func TestAPipelineNoSchedulerCycleExplainsIsAccountTriggered(t *testing.T) {
	r := baseline()
	r.Pipelines = append(r.Pipelines, pipeline{Start: 420 * s, End: 421 * s})
	rep := evaluate(r)
	if rep.AccountPipelines != 1 {
		t.Fatalf("Account-triggered = %d, want the one with no completion after it", rep.AccountPipelines)
	}
	if g := gateNamed(t, rep.Gates, gatePipelines); g.Verdict != verdictFail {
		t.Errorf("pipeline gate = %s", g.Verdict)
	}
	// A tick the wiki client's cache answered fetches nothing, which is a
	// completion with no pipeline -- never an Account-triggered one.
	r = baseline()
	r.Pipelines = r.Pipelines[:1]
	if rep := evaluate(r); rep.AccountPipelines != 0 {
		t.Errorf("cache-served ticks counted %d Account pipelines", rep.AccountPipelines)
	}
}

// TestAnUnobservedMarketLeavesThePipelineGateUnmeasured: a run with no view
// of the market's upstream, as against a remote host, reports why it could
// not count pipelines rather than passing the gate on an empty count.
func TestAnUnobservedMarketLeavesThePipelineGateUnmeasured(t *testing.T) {
	r := baseline()
	r.Pipelines, r.PipelineMarkers = nil, 0
	r.PipelinesUnobserved = "the remote host's Wiki traffic is not visible"
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gatePipelines); g.Verdict != verdictNotMeasured {
		t.Errorf("pipeline gate = %s, want NOT MEASURED", g.Verdict)
	}
	notTaken := strings.Join(rep.NotTaken, "\n")
	if !strings.Contains(notTaken, r.PipelinesUnobserved) || strings.Contains(notTaken, "fake Wiki") {
		t.Errorf("not taken = %v, want the run's own reason", rep.NotTaken)
	}
}

func TestResilienceRefusalsMustFollowTheDocumentedAllowance(t *testing.T) {
	// Two requests per second drain the burst after ~24 s; from then on
	// the limiter admits about one per second.
	build := func(refuse func(admitted, sent int, at time.Duration) bool) results {
		r := baseline()
		var kept []sample
		for _, x := range r.Samples {
			if x.Phase != phaseResilience {
				kept = append(kept, x)
			}
		}
		r.Samples = kept
		admitted := 0
		for i := 0; i < 120; i++ {
			at := 700*s + time.Duration(i)*s/2
			status, retry := 200, ""
			if refuse(admitted, i, at) {
				status, retry = 429, "1"
			} else {
				admitted++
			}
			r.Samples = append(r.Samples, sample{At: at, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: status, RetryAfter: retry, Latency: ms(20)})
		}
		return r
	}
	// The allowance exactly: admit while a whole token remains of 24 plus
	// one per elapsed second.
	documented := func(admitted, _ int, at time.Duration) bool {
		return float64(admitted+1) > 24+(at-700*s).Seconds()
	}
	rep := evaluate(build(documented))
	if g := gateNamed(t, rep.Gates, gate429); g.Verdict != verdictPass {
		t.Fatalf("documented limiter = %s (%s)", g.Verdict, g.Observed)
	}
	if rep.Resilience429 == 0 {
		t.Fatal("the scenario never exercised a refusal")
	}
	if g := gateNamed(t, evaluate(build(func(int, int, time.Duration) bool { return false })).Gates, gate429); g.Verdict != verdictFail {
		t.Errorf("a limiter that never refuses = %s", g.Verdict)
	}
	early := func(admitted, sent int, at time.Duration) bool { return sent == 3 || documented(admitted, sent, at) }
	if g := gateNamed(t, evaluate(build(early)).Gates, gate429); g.Verdict != verdictFail {
		t.Errorf("a refusal inside the burst = %s", g.Verdict)
	}
	noHeader := build(documented)
	for i := range noHeader.Samples {
		if noHeader.Samples[i].Status == 429 {
			noHeader.Samples[i].RetryAfter = ""
		}
	}
	if g := gateNamed(t, evaluate(noHeader).Gates, gate429); g.Verdict != verdictFail {
		t.Errorf("a 429 without Retry-After = %s", g.Verdict)
	}
}

func TestConcurrentRecommendationBurstUsesAggregateAllowance(t *testing.T) {
	r := baseline()
	for i := range r.Samples {
		if r.Samples[i].Phase == phaseResilience && r.Samples[i].At == 700*s {
			r.Samples[i].Batch = 1
		}
	}
	// Completion order is nondeterministic: a refused request can return
	// before an admitted request from the same synchronized burst.
	for i := range r.Samples {
		if r.Samples[i].Batch == 1 && r.Samples[i].Status == 429 {
			r.Samples[i].At -= ms(1)
		}
	}
	if g := gateNamed(t, evaluate(r).Gates, gate429); g.Verdict != verdictPass {
		t.Errorf("concurrent burst = %s (%s)", g.Verdict, g.Observed)
	}
}

// withoutResilienceRecommendations is the baseline with its resilience
// Recommendations removed, for a test to supply its own.
func withoutResilienceRecommendations() results {
	r := baseline()
	var kept []sample
	for _, x := range r.Samples {
		if x.Phase != phaseResilience || x.Kind != kindRecommend {
			kept = append(kept, x)
		}
	}
	r.Samples = kept
	return r
}

// abusiveRecommendation is a resilience Recommendation answered with status;
// a refusal carries the Retry-After the limiter documents.
func abusiveRecommendation(at time.Duration, status int, latency time.Duration) sample {
	retry := ""
	if status == 429 {
		retry = "1"
	}
	return sample{At: at, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: status, RetryAfter: retry, Latency: latency}
}

const burstSize = 30

// burstSent is when the synchronized burst sends request i.
func burstSent(i int) time.Duration { return 700*s + time.Duration(i)*time.Microsecond }

// burst replaces the resilience Recommendations with one synchronized
// burst at 700 s; answer gives each request's status and latency.
func burst(answer func(i int) (status int, latency time.Duration)) results {
	r := withoutResilienceRecommendations()
	for i := range burstSize {
		status, latency := answer(i)
		x := abusiveRecommendation(burstSent(i), status, latency)
		x.Batch = 1
		r.Samples = append(r.Samples, x)
	}
	return r
}

func TestQueuedAdmissionsMayUseTheRefillEarnedWhileQueued(t *testing.T) {
	// The server charges each request only once it holds the journal lock,
	// so the burst reaches the limiter over seconds: three admissions past
	// the burst arrive after the three refills they need.
	r := burst(func(i int) (int, time.Duration) {
		switch {
		case i < 24:
			return 200, ms(100 + 50*i)
		case i < 27:
			return 200, time.Duration(i-23)*s + ms(100)
		}
		return 429, ms(3500)
	})
	if g := gateNamed(t, evaluate(r).Gates, gate429); g.Verdict != verdictPass {
		t.Errorf("queued burst = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestAdmissionsChargedOutOfSendOrderMayShareTheLastToken(t *testing.T) {
	// 23 quick admissions leave one token. A is sent next and answered at
	// 10 s; B is sent after it and answered at 0.5 s. The server can charge
	// B with the last token and A once the bucket has refilled.
	r := burst(func(i int) (int, time.Duration) {
		switch {
		case i < 23:
			return 200, ms(50)
		case i == 23:
			return 200, 10 * s
		case i == 24:
			return 200, ms(500)
		}
		return 429, ms(300)
	})
	if g := gateNamed(t, evaluate(r).Gates, gate429); g.Verdict != verdictPass {
		t.Errorf("out-of-order burst = %s (%s)", g.Verdict, g.Observed)
	}
}

// lockedServer answers one burst as a correct server does: each request
// reaches it after a random share of the round trip and waits for the
// journal lock, which pick hands to one of the waiters, listed in arrival
// order; it is charged against the documented bucket once it holds the lock.
func lockedServer(rng *rand.Rand, pick func(rng *rand.Rand, waiting int) int) results {
	const trip, admitHold, refuseHold = 27 * time.Millisecond, 130 * time.Millisecond, 5 * time.Millisecond
	arrive, outbound := make([]time.Duration, burstSize), make([]time.Duration, burstSize)
	for i := range burstSize {
		outbound[i] = time.Duration(rng.Int64N(int64(trip)))
		arrive[i] = burstSent(i) + outbound[i]
	}
	status, latency := make([]int, burstSize), make([]time.Duration, burstSize)
	served := make([]bool, burstSize)
	tokens, last, now := recommendBurst, burstSent(0), burstSent(0)
	for range burstSize {
		var waiting []int
		for len(waiting) == 0 {
			for i := range burstSize {
				if !served[i] && arrive[i] <= now {
					waiting = append(waiting, i)
				}
			}
			if len(waiting) == 0 {
				now += time.Millisecond
			}
		}
		slices.SortFunc(waiting, func(a, b int) int { return cmp.Compare(arrive[a], arrive[b]) })
		i := waiting[pick(rng, len(waiting))]
		served[i] = true
		tokens = min(recommendBurst, tokens+(now-last).Seconds()*recommendRate)
		last = now
		if tokens >= 1 {
			tokens--
			status[i], now = 200, now+admitHold
		} else {
			status[i], now = 429, now+refuseHold
		}
		latency[i] = now + trip - outbound[i] - burstSent(i)
	}
	return burst(func(i int) (int, time.Duration) { return status[i], latency[i] })
}

func TestACorrectServerPassesWhateverOrderItsLockTakesTheBurstIn(t *testing.T) {
	cases := []struct {
		name string
		pick func(rng *rand.Rand, waiting int) int
	}{
		{"arrival", func(*rand.Rand, int) int { return 0 }},
		{"random", func(rng *rand.Rand, waiting int) int { return rng.IntN(waiting) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(1, 2))
			for n := range 300 {
				if g := gateNamed(t, evaluate(lockedServer(rng, tc.pick)).Gates, gate429); g.Verdict != verdictPass {
					t.Fatalf("burst %d = %s (%s)", n, g.Verdict, g.Observed)
				}
			}
		})
	}
}

func TestAQueuedAdmissionMayHaveBeenChargedWhileTheBucketWasFull(t *testing.T) {
	// X waits 40 s for its answer. The bucket refills by 24 s, so the server
	// can charge X then and still admit a whole fresh burst at 40 s.
	r := withoutResilienceRecommendations()
	add := func(at time.Duration, status int, latency time.Duration) {
		r.Samples = append(r.Samples, abusiveRecommendation(at, status, latency))
	}
	for range 24 {
		add(700*s, 200, ms(50))
	}
	add(700*s+time.Microsecond, 200, ms(40_100))
	for range 24 {
		add(740*s, 200, ms(50))
	}
	add(740*s+ms(60), 429, ms(20))
	if g := gateNamed(t, evaluate(r).Gates, gate429); g.Verdict != verdictPass {
		t.Errorf("admission queued through a full bucket = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestAWholeFastBurstIsAdmittedPastTheAllowance(t *testing.T) {
	r := burst(func(i int) (int, time.Duration) { return 200, ms(100 + 20*i) })
	// A later refusal keeps the gate from failing only for having none.
	r.Samples = append(r.Samples, sample{At: 701 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 429, RetryAfter: "1", Latency: ms(20)})
	g := gateNamed(t, evaluate(r).Gates, gate429)
	if g.Verdict != verdictFail || !strings.Contains(g.Observed, "6 admitted past it") {
		t.Errorf("whole fast burst = %s (%s), want 6 admitted past it", g.Verdict, g.Observed)
	}
}

func TestARefusalInsideTheBurstAllowanceFails(t *testing.T) {
	r := burst(func(i int) (int, time.Duration) {
		if i < 20 {
			return 200, ms(50)
		}
		return 429, ms(3000)
	})
	g := gateNamed(t, evaluate(r).Gates, gate429)
	if g.Verdict != verdictFail || !strings.Contains(g.Observed, "10 refused within the allowance") {
		t.Errorf("refusals with 4 tokens left = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestARefusalWithOneRefilledTokenFails(t *testing.T) {
	r := withoutResilienceRecommendations()
	for i := 0; i < 24; i++ {
		r.Samples = append(r.Samples, sample{At: 700*s + time.Duration(i)*ms(10), Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 200, Latency: ms(5)})
	}
	r.Samples = append(r.Samples, sample{At: 701 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 429, RetryAfter: "1", Latency: ms(5)})

	g := gateNamed(t, evaluate(r).Gates, gate429)
	if g.Verdict != verdictFail || !strings.Contains(g.Observed, "1 refused within the allowance") {
		t.Errorf("refusal with one refilled token = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestTimedOutRecommendationMayHaveSpentTheMissingToken(t *testing.T) {
	r := burst(func(i int) (int, time.Duration) {
		switch {
		case i < 23:
			return 200, ms(50)
		case i == 23:
			return 504, 30 * s
		default:
			return 429, ms(100)
		}
	})
	g := gateNamed(t, evaluate(r).Gates, gate429)
	if g.Verdict != verdictFail || !strings.Contains(g.Observed, "6 indeterminate refusals") || !strings.Contains(g.Observed, "0 refused within the allowance") {
		t.Errorf("timeout after possible charge = %s (%s)", g.Verdict, g.Observed)
	}
}

// flip web answers server_busy at its response deadline even after the
// work took the token, so a 503 may have spent one too.
func TestBusyRecommendationMayHaveSpentTheMissingToken(t *testing.T) {
	r := burst(func(i int) (int, time.Duration) {
		switch {
		case i < 23:
			return 200, ms(50)
		case i == 23:
			return 503, 20 * s
		default:
			return 429, ms(100)
		}
	})
	g := gateNamed(t, evaluate(r).Gates, gate429)
	if !strings.Contains(g.Observed, "0 refused within the allowance") {
		t.Errorf("busy answer after possible charge = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestIntendedRecommendationMayOvertakeABurstRefusal(t *testing.T) {
	r := burst(func(i int) (int, time.Duration) {
		if i < 23 {
			return 200, ms(50)
		}
		return 429, ms(300)
	})
	r.Samples = append(r.Samples, sample{
		At: 700*s + 100*time.Microsecond, Phase: phaseResilience,
		Kind: kindRecommend, Source: sourceIdleRecommend, Status: 200, Latency: ms(50),
	})
	g := gateNamed(t, evaluate(r).Gates, gate429)
	if g.Verdict != verdictPass {
		t.Errorf("intended admission overlapping burst refusal = %s (%s)", g.Verdict, g.Observed)
	}
}

func TestQuoteRefusalsFailTheQuotaGateInEitherProfile(t *testing.T) {
	r := baseline()
	r.Samples = append(r.Samples, sample{At: 720 * s, Phase: phaseResilience, Kind: kindQuote, Source: sourceQuoteCache, Status: 429, RetryAfter: "2", Latency: ms(5)})
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictFail {
		t.Errorf("a refused intended Quote = %s", g.Verdict)
	}
}

func TestQuoteQuotaNeedsIntendedResilienceTraffic(t *testing.T) {
	r := baseline()
	var kept []sample
	for _, x := range r.Samples {
		if x.Phase != phaseResilience || x.Kind != kindQuote {
			kept = append(kept, x)
		}
	}
	r.Samples = kept
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictNotMeasured {
		t.Errorf("no resilience Quotes = %s, want NOT MEASURED", g.Verdict)
	}
	r.Samples = append(r.Samples, sample{At: 720 * s, Phase: phaseResilience, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(5)})
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictPass {
		t.Errorf("admitted resilience Quote = %s", g.Verdict)
	}
}

func TestQuoteProbeChecksBurstAndRefillBesideIntendedTraffic(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*quoteProbe)
		want verdict
	}{
		{"burst and refill match the allowance", func(p *quoteProbe) {}, verdictPass},
		{"in-flight refill counted at either edge", func(p *quoteProbe) { p.BurstAdmitted++; p.RefillAdmitted-- }, verdictPass},
		// 1.5 s holds two refills, and 11.6 s seventeen.
		{"slow burst consistent with the allowance", func(p *quoteProbe) {
			p.BurstAdmitted, p.BurstRefusedAt, p.RefillRefusedAt = 32, ms(1_500), ms(11_600)
		}, verdictPass},
		{"burst too slow to isolate", func(p *quoteProbe) {
			p.BurstAdmitted, p.BurstRefusedAt, p.RefillRefusedAt = 37, 5*time.Second, 15*time.Second
		}, verdictNotMeasured},
		{"burst over-admitted", func(p *quoteProbe) { p.BurstAdmitted, p.RefillAdmitted = 33, 12 }, verdictFail},
		{"burst refused too early", func(p *quoteProbe) { p.BurstAdmitted, p.RefillAdmitted = 28, 17 }, verdictFail},
		{"refill at 60 per minute", func(p *quoteProbe) { p.RefillAdmitted = 10 }, verdictFail},
		{"refill never refused", func(p *quoteProbe) { p.Err = "refill: no refusal after 90 Quotes" }, verdictFail},
		{"missing retry guidance", func(p *quoteProbe) { p.RetryAfter = "" }, verdictFail},
		{"intended Plugin Quote refused", func(p *quoteProbe) { p.IntendedStatus = 429 }, verdictFail},
	} {
		t.Run(change.name, func(t *testing.T) {
			r := baseline()
			change.edit(r.QuoteProbe)
			if g := gateNamed(t, evaluate(r).Gates, gateQuoteProbe); g.Verdict != change.want {
				t.Errorf("probe = %s, want %s (%s)", g.Verdict, change.want, g.Observed)
			}
		})
	}
}

func TestRecoveryAndIntegrityGates(t *testing.T) {
	r := baseline()
	for i := range r.Samples {
		if r.Samples[i].Phase == phaseRecovery {
			r.Samples[i].Latency = 400 * time.Millisecond
		}
	}
	r.Integrity = "*** in database main ***"
	rep := evaluate(r)
	if g := endpointGate(t, rep, phaseRecovery, quoteEndpoint); g.Verdict != verdictFail {
		t.Errorf("400 ms recovery Quotes = %s", g.Verdict)
	}
	if g := gateNamed(t, rep.Gates, gateIntegrity); g.Verdict != verdictFail {
		t.Errorf("corrupt journal = %s", g.Verdict)
	}
}

func TestAProfileThatDidNotRunHasNoGates(t *testing.T) {
	r := baseline()
	delete(r.Phases, phaseResilience)
	delete(r.Phases, phaseRecovery)
	for _, g := range evaluate(r).Gates {
		if g.Profile == profileResilience {
			t.Errorf("resilience gate %s evaluated without a resilience run", g.Name)
		}
	}
}

// TestHostMeasuresATargetCannotTakeAreNamedNotFailed: a remote run without
// SSH has no server log, backup or journal to read, and says so for each.
func TestHostMeasuresATargetCannotTakeAreNamedNotFailed(t *testing.T) {
	r := baseline()
	r.Backup, r.Integrity = nil, ""
	r.BackupUnobserved, r.IntegrityUnobserved, r.ServerLogUnobserved = "needs -ssh", "needs -ssh", "needs -ssh"
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateIntegrity); g.Verdict != verdictNotMeasured || !strings.Contains(g.Observed, "needs -ssh") {
		t.Errorf("integrity gate = %s %q, want NOT MEASURED with the reason", g.Verdict, g.Observed)
	}
	notTaken := strings.Join(rep.NotTaken, "\n")
	for _, want := range []string{"backup overlap: needs -ssh", "database-busy lines in the server log: needs -ssh", "journal integrity: needs -ssh"} {
		if !strings.Contains(notTaken, want) {
			t.Errorf("not taken = %v, want %q", rep.NotTaken, want)
		}
	}
	if strings.Contains(notTaken, "no flip journal backup ran") {
		t.Errorf("not taken = %v, want the reason rather than a missing backup", rep.NotTaken)
	}
	// A zero from the response bodies alone is not a clean server log.
	for _, name := range []string{gateNoBusy, gateResErrors} {
		if g := gateNamed(t, rep.Gates, name); g.Verdict != verdictNotMeasured || !strings.Contains(g.Observed, "server log not read") {
			t.Errorf("%s with the log unread = %s %q, want NOT MEASURED", name, g.Verdict, g.Observed)
		}
	}
}

// TestFailuresSeenWithoutTheServerLogStillFail: the log can only add to what
// the responses already showed.
func TestFailuresSeenWithoutTheServerLogStillFail(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(*sample)
		gates []string
	}{
		{"a busy response body", func(x *sample) { x.Busy = true }, []string{gateNoBusy, gateResErrors}},
		{"a 5xx", func(x *sample) { x.Status = 503 }, []string{gateNo5xx, gateResErrors}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := baseline()
			r.ServerLogUnobserved = "needs -ssh"
			for _, p := range []phase{phaseSoak, phaseRecovery} {
				for i := range r.Samples {
					if r.Samples[i].Phase == p {
						c.edit(&r.Samples[i])
						break
					}
				}
			}
			rep := evaluate(r)
			for _, name := range c.gates {
				if g := gateNamed(t, rep.Gates, name); g.Verdict != verdictFail {
					t.Errorf("%s = %s %q, want FAIL", name, g.Verdict, g.Observed)
				}
			}
		})
	}
}

func TestAQuoteProbeThatCouldNotRunIsNamedNotFailed(t *testing.T) {
	r := baseline()
	r.QuoteProbe = &quoteProbe{Unobserved: "needs two Accounts and an item outside the Market Snapshot"}
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateQuoteProbe); g.Verdict != verdictNotMeasured {
		t.Errorf("probe gate = %s %q, want NOT MEASURED", g.Verdict, g.Observed)
	}
	if want := "on-demand Quote probe: needs two Accounts"; !strings.Contains(strings.Join(rep.NotTaken, "\n"), want) {
		t.Errorf("not taken = %v, want %q", rep.NotTaken, want)
	}
}

// TestAFailedBackupIsNotOverlap: a backup that failed may never have touched
// the journal, so the overlap measure leaves its requests out.
func TestAFailedBackupIsNotOverlap(t *testing.T) {
	r := baseline()
	r.Backup = &backupRun{Start: 400 * s, End: 500 * s, Err: "exit status 1"}
	noBackup := baseline()
	noBackup.Backup = nil
	if got, want := evaluate(r).SoakOverlapN, evaluate(noBackup).SoakOverlapN; got != want {
		t.Errorf("overlap n = %d, want the cycles' %d alone", got, want)
	}
}

// TestBackupLatencyIsReportedApartFromCycles: the overlap measure pools cycles
// and the backup, so the report also gives the backup's own p95 to say which
// one a slow overlap came from.
func TestBackupLatencyIsReportedApartFromCycles(t *testing.T) {
	r := baseline()
	// The backup runs alone, after the cycle; its requests are slower than
	// the cycle's.
	r.Backup = &backupRun{Start: 400 * s, End: 409 * s}
	for i := range r.Samples {
		if r.Backup.Start <= r.Samples[i].At && r.Samples[i].At <= r.Backup.End {
			r.Samples[i].Latency = ms(900)
		}
	}
	rep := evaluate(r)
	if rep.SoakBackupP95 != ms(900) || rep.SoakBackupN != 10 {
		t.Errorf("backup p95 = %v over %d, want 900ms over 10", rep.SoakBackupP95, rep.SoakBackupN)
	}
	noBackup := baseline()
	noBackup.Backup = nil
	cycles := evaluate(noBackup).SoakOverlapN
	if rep.SoakOverlapN != rep.SoakBackupN+cycles {
		t.Errorf("overlap n = %d, want the backup's %d and the cycles' %d", rep.SoakOverlapN, rep.SoakBackupN, cycles)
	}

	r.Backup.Err = "exit status 1"
	if rep := evaluate(r); rep.SoakBackupN != 0 {
		t.Errorf("failed backup measured over %d requests, want none", rep.SoakBackupN)
	}
}

func TestLatencyIsReportedPerRequestTypeInEachPhase(t *testing.T) {
	r := baseline()
	for at := 100 * s; at < 700*s; at += 10 * s {
		r.Samples = append(r.Samples, sample{At: at, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(900)})
	}
	rep := evaluate(r)
	soak := rep.ByKind[phaseSoak]
	if got := soak[kindQuote]; got.P95 != ms(900) || got.N != 60 {
		t.Errorf("soak quote = %+v, want 900ms over 60", got)
	}
	// The one slow kind does not drag the fast kind's p95, though it moves
	// the phase's.
	if got := soak[kindLastBuy]; got.P95 != ms(40) || got.N != 600 {
		t.Errorf("soak last-buy = %+v, want 40ms over 600", got)
	}
	if rep.P95[phaseSoak] < ms(600) {
		t.Errorf("soak p95 = %v, want the slow kind to show", rep.P95[phaseSoak])
	}
	if got := rep.ByKind[phaseRecovery][kindQuote]; got.P95 != ms(30) || got.N != 40 {
		t.Errorf("recovery quote = %+v, want 30ms over 40", got)
	}
	if _, ok := rep.ByKind[phaseRecovery][kindLastBuy]; ok {
		t.Errorf("recovery reports a kind it never sent: %+v", rep.ByKind[phaseRecovery])
	}
}

func TestSlowestSoakWindowNamesTheMomentAndItsMix(t *testing.T) {
	r := baseline()
	r.LoadStarted = time.Date(2026, 10, 27, 14, 0, 0, 0, time.UTC)
	// Drop the overlap contention so one burst outside it is the slowest.
	for i := range r.Samples {
		if r.Samples[i].Phase == phaseSoak {
			r.Samples[i].Latency = ms(40)
		}
	}
	for i := 0; i < 5; i++ {
		r.Samples = append(r.Samples, sample{At: 523*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindRecommend, Source: sourceTopUp, Status: 200, Latency: ms(800)})
	}
	// A warm-up spike is not the soak's.
	r.Samples = append(r.Samples, sample{At: 50 * s, Phase: phaseWarmup, Kind: kindQuote, Status: 200, Latency: 5 * s})
	rep := evaluate(r)
	w := rep.SlowestWindow
	if w == nil {
		t.Fatal("no slowest window")
	}
	if w.From != 520*s || w.To != 530*s {
		t.Errorf("window = %v-%v, want 520s-530s", w.From, w.To)
	}
	if want := time.Date(2026, 10, 27, 14, 8, 40, 0, time.UTC); !w.Wall.Equal(want) {
		t.Errorf("wall = %v, want %v", w.Wall, want)
	}
	if w.P95 != ms(800) || w.N != 15 {
		t.Errorf("window p95 = %v over %d, want 800ms over 15", w.P95, w.N)
	}
	if w.Mix[kindRecommend] != 5 || w.Mix[kindLastBuy] != 10 || len(w.Mix) != 2 {
		t.Errorf("mix = %v", w.Mix)
	}
	if w.Overlap != 0 {
		t.Errorf("overlap = %d outside any cycle or backup", w.Overlap)
	}
}

func TestSlowestSoakWindowCountsItsOverlapRequests(t *testing.T) {
	rep := evaluate(baseline())
	w := rep.SlowestWindow
	if w == nil || w.From != 350*s || w.P95 != ms(600) {
		t.Fatalf("window = %+v, want the cycle and backup at 350s", w)
	}
	if w.Overlap != w.N {
		t.Errorf("overlap = %d of %d, want every request inside the cycle and backup", w.Overlap, w.N)
	}
}

func TestLatencyBreakdownLeavesGateVerdictsAlone(t *testing.T) {
	r := baseline()
	// A slow kind confined to one window fails its endpoint's gate.
	for at := 500 * s; at < 510*s; at += s {
		r.Samples = append(r.Samples, sample{At: at, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(700)})
	}
	for i := 0; i < 30; i++ {
		r.Samples = append(r.Samples, sample{At: 505 * s, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(700)})
	}
	rep := evaluate(r)
	if g := endpointGate(t, rep, phaseSoak, quoteEndpoint); g.Verdict != verdictFail {
		t.Errorf("soak quote = %s (%s), want FAIL", g.Verdict, g.Observed)
	}
	if w := rep.SlowestWindow; w == nil || w.From != 500*s || w.Mix[kindQuote] != 40 {
		t.Errorf("window = %+v, want the slow Quotes at 500s", w)
	}
}

func TestNoSoakHasNoSlowestWindow(t *testing.T) {
	r := baseline()
	delete(r.Phases, phaseSoak)
	if w := evaluate(r).SlowestWindow; w != nil {
		t.Errorf("window = %+v without a soak", w)
	}
}
