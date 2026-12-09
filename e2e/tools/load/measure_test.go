package main

import (
	"bytes"
	"fmt"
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

// baseline is a passing run: a soak whose one scheduler cycle and backup
// overlap, and steady memory.
func baseline() results {
	r := results{
		TickInterval: 300 * s,
		Phases: map[phase]interval{
			phaseWarmup: {From: 0, To: 100 * s},
			phaseSoak:   {From: 100 * s, To: 700 * s},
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
		RSS:          []rssSample{{At: 90 * s, KiB: 100_000}, {At: 101 * s, KiB: 200_000}, {At: 690 * s, KiB: 210_000}},
		RSSAvailable: true,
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
	for at := 20 * s; at < 60*s; at += s {
		add(at, phaseWarmup, kindQuote, sourceQuoteCache, 200, ms(30))
	}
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
			t.Errorf("gate %s = %s (%s)", g.Name, g.Verdict, g.Observed)
		}
	}
	if len(rep.NotTaken) != 0 {
		t.Errorf("not taken = %v", rep.NotTaken)
	}
}

// withEveryEndpoint gives the soak a fast, measured request count on every
// endpoint, so each latency gate has a verdict.
func withEveryEndpoint(r results) results {
	iv := r.Phases[phaseSoak]
	for _, e := range endpoints {
		for i := 0; i < endpointMinRequests; i++ {
			at := iv.From + time.Duration(i)*(iv.To-iv.From)/endpointMinRequests
			r.Samples = append(r.Samples, sample{At: at, Phase: phaseSoak, Kind: e.Kinds[0], Planned: e.Kinds[0], Source: sourceInteraction, Status: 200, Latency: ms(20)})
		}
	}
	return r
}

func endpointGate(t *testing.T, rep report, path string) gate {
	t.Helper()
	return gateNamed(t, rep.Gates, endpointGateName(path))
}

const (
	recommendationsEndpoint   = "POST /api/characters/{character}/recommendations"
	quoteEndpoint             = "GET /api/characters/{character}/quote/{item}"
	offerObservationsEndpoint = "POST /api/characters/{character}/offer-observations"
	taxConfigEndpoint         = "GET /api/tax-config"
)

func TestEveryEndpointIsGatedInTheSoak(t *testing.T) {
	rep := evaluate(withEveryEndpoint(baseline()))
	for _, e := range endpoints {
		g := endpointGate(t, rep, e.Path)
		if g.Verdict != verdictPass {
			t.Errorf("%s = %s (%s)", g.Name, g.Verdict, g.Observed)
		}
		if want := fmt.Sprintf("<= %d ms", e.Budget.Milliseconds()); g.Threshold != want {
			t.Errorf("%s threshold = %q, want %q", g.Name, g.Threshold, want)
		}
	}
}

func TestASlowRequestDuringASchedulerCycleFailsItsEndpoint(t *testing.T) {
	r := withEveryEndpoint(baseline())
	// The cycle runs 650 s - 655 s, apart from the backup.
	for at := 650 * s; at <= 655*s; at += s {
		r.Samples = append(r.Samples, sample{At: at, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(900)})
	}
	rep := evaluate(r)
	if g := endpointGate(t, rep, quoteEndpoint); g.Verdict != verdictFail || !strings.Contains(g.Observed, "26 requests") {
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
		if g := endpointGate(t, evaluate(r), recommendationsEndpoint); g.Verdict != c.want {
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
	g := endpointGate(t, evaluate(r), offerObservationsEndpoint)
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
	g := endpointGate(t, evaluate(r), taxConfigEndpoint)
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
	if g := endpointGate(t, rep, "GET /api/characters/{character}/last-buy/{item}"); g.Verdict != verdictPass {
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

func TestEveryRequestMustSucceed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		at     time.Duration
		p      phase
		k      kind
		status int
	}{
		{"warm-up Quote", 20 * s, phaseWarmup, kindQuote, 422},
		{"soak Quote", 200 * s, phaseSoak, kindQuote, 422},
		{"soak Recommendation refused", 200 * s, phaseSoak, kindRecommend, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := baseline()
			r.Samples = append(r.Samples, sample{At: tc.at, Phase: tc.p, Kind: tc.k, Source: sourceInteraction, Status: tc.status, RetryAfter: "1"})
			if g := gateNamed(t, evaluate(r).Gates, gateIntendedSuccess); g.Verdict != verdictFail {
				t.Errorf("%s answered %d: %s (%s)", tc.k, tc.status, g.Verdict, g.Observed)
			}
		})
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
	for _, name := range []string{gateMemoryPeak, gateMemoryGrowth} {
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
	g := gateNamed(t, evaluate(r).Gates, gateMemoryPeak)
	if g.Verdict != verdictFail {
		t.Errorf("peak = %s (%s), want FAIL", g.Verdict, g.Observed)
	}
	if want := "642.0 MiB (449.0 MiB resident + 193.0 MiB swapped)"; g.Observed != want {
		t.Errorf("peak observed %q, want %q", g.Observed, want)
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
	}
	rep := evaluate(r)
	if rep.Peak != r.RSS[1] {
		t.Errorf("peak = %+v, want the soak's first sample", rep.Peak)
	}
	if g := gateNamed(t, rep.Gates, gateMemoryPeak); g.Verdict != verdictFail || g.Observed != "530.0 MiB (530.0 MiB resident + 0.0 MiB swapped)" {
		t.Errorf("peak = %s (%s), want FAIL on the sum", g.Verdict, g.Observed)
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
	for _, name := range []string{gateMemoryPeak, gateMemoryGrowth} {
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

func TestQuoteRefusalsFailTheQuotaGate(t *testing.T) {
	r := baseline()
	r.Samples = append(r.Samples, sample{At: 200 * s, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 429, RetryAfter: "2", Latency: ms(5)})
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictFail {
		t.Errorf("a refused Quote = %s", g.Verdict)
	}
}

func TestQuoteQuotaNeedsPluginQuotes(t *testing.T) {
	r := baseline()
	r.Samples = slices.DeleteFunc(r.Samples, func(x sample) bool { return x.Kind == kindQuote })
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictNotMeasured {
		t.Errorf("no Quotes = %s, want NOT MEASURED", g.Verdict)
	}
	r.Samples = append(r.Samples, sample{At: 200 * s, Phase: phaseSoak, Kind: kindQuote, Source: sourceQuoteCache, Status: 200, Latency: ms(5)})
	if g := gateNamed(t, evaluate(r).Gates, gateQuoteQuota); g.Verdict != verdictPass {
		t.Errorf("admitted Quote = %s", g.Verdict)
	}
}

func TestACorruptJournalFailsItsGate(t *testing.T) {
	r := baseline()
	r.Integrity = "*** in database main ***"
	if g := gateNamed(t, evaluate(r).Gates, gateIntegrity); g.Verdict != verdictFail {
		t.Errorf("corrupt journal = %s", g.Verdict)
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
	if g := gateNamed(t, rep.Gates, gateNoBusy); g.Verdict != verdictNotMeasured || !strings.Contains(g.Observed, "server log not read") {
		t.Errorf("busy gate with the log unread = %s %q, want NOT MEASURED", g.Verdict, g.Observed)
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
		{"a busy response body", func(x *sample) { x.Busy = true }, []string{gateNoBusy}},
		{"a 5xx", func(x *sample) { x.Status = 503 }, []string{gateNo5xx}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := baseline()
			r.ServerLogUnobserved = "needs -ssh"
			c.edit(&r.Samples[0])
			rep := evaluate(r)
			for _, name := range c.gates {
				if g := gateNamed(t, rep.Gates, name); g.Verdict != verdictFail {
					t.Errorf("%s = %s %q, want FAIL", name, g.Verdict, g.Observed)
				}
			}
		})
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
	if got := rep.ByKind[phaseWarmup][kindQuote]; got.P95 != ms(30) || got.N != 40 {
		t.Errorf("warm-up quote = %+v, want 30ms over 40", got)
	}
	if _, ok := rep.ByKind[phaseWarmup][kindLastBuy]; ok {
		t.Errorf("warm-up reports a kind it never sent: %+v", rep.ByKind[phaseWarmup])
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
	if g := endpointGate(t, rep, quoteEndpoint); g.Verdict != verdictFail {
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
