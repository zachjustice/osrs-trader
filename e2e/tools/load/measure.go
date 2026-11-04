package main

// measure.go turns what a run observed into the recorded measures and the
// public-readiness gates. It is pure: the runner gathers results, and
// evaluate decides, so every gate's arithmetic is testable without a server.

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type phase string

const (
	phaseWarmup     phase = "warm-up"
	phaseSoak       phase = "soak"
	phaseResilience phase = "resilience"
	phaseRecovery   phase = "recovery"
)

var phaseOrder = []phase{phaseWarmup, phaseSoak, phaseResilience, phaseRecovery}

const (
	profileRepresentative = "representative"
	profileResilience     = "resilience"
)

// The gate thresholds. They are the release criteria, not tunables.
const (
	memoryLimitKiB   = 512 * 1024
	memoryGrowthMax  = 0.10
	recommendRate    = 1.0 // per second: 60 per minute
	recommendBurst   = 24.0
	missedBoundaryAt = 1.5 // completion gap, in intervals, that means a dropped tick
	quoteBurst       = 30
	quoteRefill      = time.Minute / 90
	quoteSlowBurst   = 3 * quoteRefill // a burst slower than this was not isolated
	// memorySettle is how long after a scheduler cycle or the backup ends
	// that the growth gate still ignores memory: the process takes some
	// seconds to fall back to its floor.
	memorySettle = 30 * time.Second
	// latencyWindow is short enough to point at a moment in the host's logs
	// and long enough to hold a request mix.
	latencyWindow = 10 * time.Second
	// endpointMinRequests is the fewest requests whose p95 an endpoint's
	// gate judges: below it, one slow request is the p95.
	endpointMinRequests = 20
)

// endpoint is one route the Plugin calls and the p95 budget its gate
// holds every request to, whatever else ran on the host at the time: the
// person waiting cannot tell a scheduler cycle or backup apart. Kinds that
// share a route share its budget; the report's per-kind table still says
// which of them was slow.
type endpoint struct {
	Path   string
	Kinds  []kind
	Budget time.Duration
	// Route is the server's route pattern, which its slow-request log
	// lines name.
	Route string
}

// endpoints are the maintainer's 2026-10-31 budgets. Recommendations get
// more because they are the only request that scores.
var endpoints = []endpoint{
	{"POST /api/characters/{character}/recommendations", []kind{kindRecommend}, 500 * time.Millisecond, "POST /api/characters/{character_id}/recommendations"},
	{"POST /api/characters/{character}/decisions", []kind{kindDecision}, 250 * time.Millisecond, "POST /api/characters/{character_id}/decisions"},
	{"GET /api/characters/{character}/quote/{item}", []kind{kindQuote}, 250 * time.Millisecond, "GET /api/characters/{character_id}/quote/{item_id}"},
	{"GET /api/characters/{character}/last-buy/{item}", []kind{kindLastBuy}, 250 * time.Millisecond, "GET /api/characters/{character_id}/last-buy/{item_id}"},
	{"POST /api/characters/{character}/offer-observations", []kind{kindEvidence, kindSlotChange}, 250 * time.Millisecond, "POST /api/characters/{character_id}/offer-observations"},
	{"GET /api/characters/{character}/slots", []kind{kindSlots}, 250 * time.Millisecond, "GET /api/characters/{character_id}/slots"},
	{"GET /api/tax-config", []kind{kindTaxConfig}, 250 * time.Millisecond, "GET /api/tax-config"},
}

// latencyPhases are the phases whose endpoints are gated, each in the
// profile it belongs to.
var latencyPhases = []struct {
	Phase   phase
	Profile string
}{{phaseSoak, profileRepresentative}, {phaseRecovery, profileResilience}}

func endpointGateName(p phase, path string) string {
	return fmt.Sprintf("p95 latency, %s, %s", p, path)
}

const (
	gateNo5xx           = "unexpected 5xx"
	gateNoBusy          = "surfaced database-busy errors"
	gateIntendedSuccess = "intended requests succeed"
	gateMemoryPeak      = "peak resident plus swapped memory"
	gateMemoryGrowth    = "post-warm-up memory growth"
	gateCycles          = "scheduler cycles finish before the next boundary"
	gatePipelines       = "Account-triggered full pipelines"
	gate429             = "Recommendation 429 behavior"
	gateQuoteQuota      = "Quote quota admits intended Plugin traffic"
	gateQuoteProbe      = "on-demand Quote burst and refill"
	gateResMemory       = "bounded resident plus swapped memory"
	gateResErrors       = "unexpected 5xx and database-busy errors"
	gateIntegrity       = "no journal corruption"
)

type sample struct {
	At    time.Duration // when it was sent, from the start of load
	Phase phase
	Kind  kind
	// Planned is the kind the plan asked for, which differs from Kind when
	// a Decision went out as a Recommendation for want of advice.
	Planned    kind
	Source     source
	Account    int
	Batch      int // synchronized Recommendation burst; 0 for other traffic
	Status     int // 0: no response at all
	Latency    time.Duration
	RetryAfter string
	Busy       bool // the body surfaced a database-busy error
	// Code is the error code the server's JSON body carried, empty where
	// the body had none, as for a proxy's 502.
	Code string
}

type interval struct{ From, To time.Duration }

func (i interval) contains(at time.Duration) bool { return at >= i.From && at <= i.To }

// rssSample.At counts from load start, so a setup sample's is negative and
// falls in no phase; Step names the setup step it was taken in. KiB is
// resident memory and SwapKiB what the host swapped out: a host short of
// memory could otherwise pass the memory gates by swapping, so the gates
// judge their sum. Both are flip web's and the scorer's together, which Web
// and Scorer hold apart: the cycle's peak moved to the scorer but stays on
// the same host (ADR 0021), so a gate on flip web alone would pass only
// because it stopped seeing the cycle.
type rssSample struct {
	At      time.Duration
	CPU     *cpuSample // diagnostic counters taken with this memory read
	KiB     int64
	SwapKiB int64
	// SwapUnknown marks a host that cannot report swapped memory, such as
	// macOS; its total is resident memory alone.
	SwapUnknown bool
	Web, Scorer processMemory
	Step        string
}

// missedSample is a memory sample not taken because a unit was restarting
// through both of its reads; At and Step are as an rssSample's.
type missedSample struct {
	At     time.Duration
	Step   string
	Reason string
}

// processMemory is one process's resident and swapped memory.
type processMemory struct {
	KiB, SwapKiB int64
	SwapUnknown  bool
}

func (m rssSample) total() int64     { return m.KiB + m.SwapKiB }
func (p processMemory) total() int64 { return p.KiB + p.SwapKiB }

// bothProcesses is one sample from flip web's and the scorer's readings,
// which each read must supply: a sample missing either would be a smaller
// sum, not a smaller footprint.
func bothProcesses(web, scorer processMemory) rssSample {
	return rssSample{KiB: web.KiB + scorer.KiB, SwapKiB: web.SwapKiB + scorer.SwapKiB,
		SwapUnknown: web.SwapUnknown || scorer.SwapUnknown, Web: web, Scorer: scorer}
}

// The setup steps a resident memory sample can fall in, in run order.
const (
	setupProvision = "creating Test Accounts"
	setupSignIn    = "signing in Test Accounts and linking devices"
	setupAdmin     = "signing in the administrator"
	setupSnapshot  = "waiting for the first Market Snapshot"
	setupQuotePool = "finding the items the Market Snapshot holds"
)

// completion is one finished scheduler tick observed in administrator health.
type completion struct {
	At          time.Duration // health poll, used only to order observations
	StartedAt   time.Duration
	CompletedAt time.Duration
	Scheduler   string
}

// quoteProbe times are from the first burst request; each count is what was
// admitted before the refusal that ended its stage.
type quoteProbe struct {
	BurstAdmitted   int
	BurstRefusedAt  time.Duration
	RetryAfter      string
	RefillAdmitted  int
	RefillRefusedAt time.Duration
	IntendedStatus  int
	Err             string
	// Unobserved names why the probe could not run at all, which is not a
	// failure of the limiter.
	Unobserved string
}

// pipeline is one full market fetch seen at the fake Wiki.
type pipeline struct {
	Start, End time.Duration
	Requests   int
}

type backupRun struct {
	Start, End time.Duration
	Err        string
	Line       string
}

type results struct {
	// LoadStarted is the wall-clock instant every sample's At counts from.
	LoadStarted  time.Time
	TickInterval time.Duration
	Phases       map[phase]interval
	Samples      []sample

	RSS          []rssSample
	RSSAvailable bool
	RSSError     string
	// RSSMissed are the samples a unit's restart cost, which leave memory
	// available.
	RSSMissed []missedSample

	Completions []completion
	HealthPolls map[string]int // administrator scheduler state per poll
	HealthError string
	QuoteProbe  *quoteProbe

	// PipelineMarkers is how many globally admitted items the run never
	// quotes, so only a full pipeline fetches them.
	PipelineMarkers int
	// PipelinesUnobserved says why the run could not see the market's
	// upstream at all; it is empty when the fake Wiki counted.
	PipelinesUnobserved string
	Pipelines           []pipeline
	WikiRequests        map[string]int

	Backup          *backupRun
	Integrity       string
	ServerBusyLines int
	// ScorerCycles are the scorer log's cycles, one per `market pass` line,
	// on the host's clock; ScorerLogUnobserved says why they could not be
	// read.
	ScorerCycles        []scorerCycle
	ScorerLogUnobserved string
	// SlowRequests are the server log's lines for requests over 250 ms.
	SlowRequests []slowRequest
	// HostClockOffset is the host clock minus the harness clock,
	// measured near LoadStarted. Slow-request starts and collector runs come
	// from the host's clock, while phase boundaries come from the harness's.
	HostClockOffset time.Duration
	// Each names why the target could not take that host-side measure at
	// all; empty when it was taken or attempted.
	BackupUnobserved    string
	IntegrityUnobserved string
	ServerLogUnobserved string
	// SlowRequestsUnobserved says why the server log could be read but its
	// timestamps could not be aligned to the harness's phase boundaries.
	SlowRequestsUnobserved string
	// CollectorRuns are the host's `flip collect` runs from its systemd
	// journal, on the host's clock; CollectorUnobserved says why they could
	// not be read.
	CollectorRuns       []collectorRun
	CollectorUnobserved string
	// UnitRestarts are flip-web's and flip-scorer's restarts from the host's
	// systemd journal, on the host's clock; RestartsUnobserved says why they
	// could not be read.
	UnitRestarts       []unitRestart
	RestartsUnobserved string
	// ObservedUntil is when health and the fake Wiki were last read.
	ObservedUntil time.Duration
}

type verdict string

const (
	verdictPass        verdict = "PASS"
	verdictFail        verdict = "FAIL"
	verdictNotMeasured verdict = "NOT MEASURED"
)

type gate struct {
	Profile   string
	Name      string
	Threshold string
	Observed  string
	Verdict   verdict
}

// latencyStat is a p95 and the request count it was taken over.
type latencyStat struct {
	P95 time.Duration
	N   int
}

// window is the soak's slowest fixed window, from the soak's start, so a
// latency failure can be lined up with the host's logs.
type window struct {
	From, To time.Duration
	Wall     time.Time // UTC wall clock at From
	P95      time.Duration
	N        int
	Mix      map[kind]int
	Overlap  int // requests during a scheduler cycle or backup
	// Collector is the requests during a `flip collect` run, which Overlap
	// does not count.
	Collector int
}

type report struct {
	Gates    []gate
	NotTaken []string

	Status map[phase]map[int]int
	P95    map[phase]time.Duration
	Counts map[phase]int
	ByKind map[phase]map[kind]latencyStat

	SlowestWindow *window

	// SoakOverlap is the soak's requests during a scheduler cycle or the
	// backup. No gate judges it apart: it says whether a slow endpoint was
	// slow because of them.
	SoakOverlapP95 time.Duration
	SoakOverlapN   int
	// SoakBackup is the soak's requests during the backup, whether or not a
	// cycle ran too. The overlap measure pools both, so this says whether a
	// slow overlap came from the backup.
	SoakBackupP95 time.Duration
	SoakBackupN   int
	// CollectorRuns are the `flip collect` runs that overlap the load, and
	// SoakCollector the soak's requests during one. Both are diagnostic:
	// unlike a cycle or the backup, a collector run never excuses a memory
	// sample from the growth gate.
	CollectorRuns    []collectorSpan
	SoakCollectorP95 time.Duration
	SoakCollectorN   int
	// Restarts are the flip-web and flip-scorer restarts that overlap the
	// load. They are diagnostic, like collector runs: a deploy should fail
	// nothing, so no gate excuses a request or memory sample one overlapped.
	Restarts []restartSpan
	// UnexpectedStatuses are the statuses the gates count against the run,
	// by request type and minute of the load, so a failure can be lined up
	// with what the host was doing then.
	UnexpectedStatuses []statusMinute

	// Each peak is the sample with the most resident plus swapped memory;
	// a zero At with zero memory is no sample.
	Peak, ResiliencePeak, SetupPeak, LoadPeak rssSample
	// First and Last are the soak's first and last samples. GrowthFrom and
	// GrowthTo are the first and last outside a scheduler cycle or the
	// backup and its settling margin, which the growth gate compares: a
	// cycle lifts memory for a minute, so the soak's ends would judge where
	// the boundaries fell rather than whether memory grew.
	First, Last, GrowthFrom, GrowthTo rssSample
	Growth                            float64
	GrowthMeasured                    bool
	// GrowthUnmeasured names why the growth gate could not compare its
	// eligible endpoint samples. It is set by evaluate so the gate and the
	// rendered measure describe the same missing evidence.
	GrowthUnmeasured string

	CycleDurations   []time.Duration
	CompletionGaps   []time.Duration
	PipelineCount    int
	AccountPipelines int
	Resilience429    int
	Quote429         int

	// DecisionsPlanned counts each phase's planned Decisions, and
	// DecisionsAsRecommendations those sent as Recommendations because
	// their Account had no advice with an item yet.
	DecisionsPlanned, DecisionsAsRecommendations map[phase]int

	// Slow is each gated phase's slow requests by endpoint path, from the
	// server log.
	Slow map[phase]map[string]slowSummary
}

// percentile is the nearest-rank percentile; zero for no samples.
func percentile(latencies []time.Duration, p float64) time.Duration {
	if len(latencies) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), latencies...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func check(ok bool) verdict {
	if ok {
		return verdictPass
	}
	return verdictFail
}

func evaluate(r results) report {
	rep := report{
		Status:           map[phase]map[int]int{},
		P95:              map[phase]time.Duration{},
		Counts:           map[phase]int{},
		ByKind:           map[phase]map[kind]latencyStat{},
		GrowthUnmeasured: "no representative soak in this run",

		DecisionsPlanned:           map[phase]int{},
		DecisionsAsRecommendations: map[phase]int{},
	}
	_, representative := r.Phases[phaseSoak]
	_, resilience := r.Phases[phaseResilience]
	observedUntil := r.ObservedUntil
	for _, p := range r.Phases {
		observedUntil = max(observedUntil, p.To)
	}

	byPhase := map[phase][]time.Duration{}
	byKind := map[phase]map[kind][]time.Duration{}
	quoteCount := 0
	for _, x := range r.Samples {
		if rep.Status[x.Phase] == nil {
			rep.Status[x.Phase] = map[int]int{}
			byKind[x.Phase] = map[kind][]time.Duration{}
		}
		rep.Status[x.Phase][x.Status]++
		byPhase[x.Phase] = append(byPhase[x.Phase], x.Latency)
		byKind[x.Phase][x.Kind] = append(byKind[x.Phase][x.Kind], x.Latency)
		if x.Planned == kindDecision {
			rep.DecisionsPlanned[x.Phase]++
			if x.Kind != kindDecision {
				rep.DecisionsAsRecommendations[x.Phase]++
			}
		}
		if x.Kind == kindQuote && ((resilience && x.Phase == phaseResilience) || (!resilience && (x.Phase == phaseWarmup || x.Phase == phaseSoak))) {
			quoteCount++
			if x.Status == 429 {
				rep.Quote429++
			}
		}
		if x.Phase == phaseResilience && x.Status == 429 {
			rep.Resilience429++
		}
	}
	for p, l := range byPhase {
		rep.P95[p], rep.Counts[p] = percentile(l, 0.95), len(l)
	}
	for p, kinds := range byKind {
		rep.ByKind[p] = map[kind]latencyStat{}
		for k, l := range kinds {
			rep.ByKind[p][k] = latencyStat{P95: percentile(l, 0.95), N: len(l)}
		}
	}

	// Each completion is the cycle of the newest pipeline before it; any
	// other pipeline since the previous completion had no cycle to explain
	// it. A tick the wiki client's cache answered is a completion with no
	// pipeline, which is harmless.
	pipelines := append([]pipeline(nil), r.Pipelines...)
	sort.Slice(pipelines, func(i, j int) bool { return pipelines[i].Start < pipelines[j].Start })
	completions := append([]completion(nil), r.Completions...)
	sort.Slice(completions, func(i, j int) bool { return completions[i].At < completions[j].At })
	rep.PipelineCount = len(pipelines)
	var overlaps []interval
	next := 0
	for ci, c := range completions {
		if ci > 0 {
			rep.CompletionGaps = append(rep.CompletionGaps, c.CompletedAt-completions[ci-1].CompletedAt)
		}
		rep.CycleDurations = append(rep.CycleDurations, c.CompletedAt-c.StartedAt)
		overlaps = append(overlaps, interval{c.StartedAt, c.CompletedAt})
		matched := -1
		for next < len(pipelines) && pipelines[next].Start < c.CompletedAt {
			if matched >= 0 {
				rep.AccountPipelines++
				overlaps = append(overlaps, interval{pipelines[matched].Start, pipelines[matched].End})
			}
			matched = next
			next++
		}
		if matched >= 0 {
			overlaps = append(overlaps, interval{pipelines[matched].Start, c.CompletedAt})
		}
	}
	for _, p := range pipelines[next:] {
		overlaps = append(overlaps, interval{p.Start, p.End})
		// A pipeline started within one interval of the last observation
		// may simply not have finished yet.
		if p.Start < observedUntil-r.TickInterval {
			rep.AccountPipelines++
		}
	}
	// A failed backup may never have touched the journal, so its interval
	// is not known contention.
	var backup *interval
	if r.Backup != nil && r.Backup.Err == "" {
		backup = &interval{r.Backup.Start, r.Backup.End}
		overlaps = append(overlaps, *backup)
	}

	// The scorer's own log marks its cycles even where administrator health
	// is not read.
	if r.ScorerLogUnobserved == "" {
		overlaps = append(overlaps, scorerIntervals(r)...)
	}
	if r.CollectorUnobserved == "" {
		rep.CollectorRuns = collectorSpans(r, observedUntil)
	}
	if r.RestartsUnobserved == "" {
		rep.Restarts = restartSpans(r, observedUntil)
	}
	rep.UnexpectedStatuses = unexpectedByMinute(r.Samples)

	var overlap, duringBackup, duringCollector []time.Duration
	if soak, ok := r.Phases[phaseSoak]; ok {
		windows := map[int]*window{}
		windowLatencies := map[int][]time.Duration{}
		for _, x := range r.Samples {
			if x.Phase != phaseSoak || !soak.contains(x.At) {
				continue
			}
			inOverlap := false
			for _, o := range overlaps {
				if o.contains(x.At) {
					inOverlap = true
					break
				}
			}
			if inOverlap {
				overlap = append(overlap, x.Latency)
			}
			if backup != nil && backup.contains(x.At) {
				duringBackup = append(duringBackup, x.Latency)
			}
			inCollector := slices.ContainsFunc(rep.CollectorRuns, func(c collectorSpan) bool { return c.contains(x.At) })
			if inCollector {
				duringCollector = append(duringCollector, x.Latency)
			}
			i := int((x.At - soak.From) / latencyWindow)
			w := windows[i]
			if w == nil {
				from := soak.From + time.Duration(i)*latencyWindow
				w = &window{From: from, To: from + latencyWindow, Wall: r.LoadStarted.Add(from).UTC(), Mix: map[kind]int{}}
				windows[i] = w
			}
			w.N++
			w.Mix[x.Kind]++
			if inOverlap {
				w.Overlap++
			}
			if inCollector {
				w.Collector++
			}
			windowLatencies[i] = append(windowLatencies[i], x.Latency)
		}
		// Ties go to the earliest window, the first moment to look at.
		for _, i := range slices.Sorted(maps.Keys(windows)) {
			w := windows[i]
			w.P95 = percentile(windowLatencies[i], 0.95)
			if rep.SlowestWindow == nil || w.P95 > rep.SlowestWindow.P95 {
				rep.SlowestWindow = w
			}
		}
	}
	rep.SoakOverlapP95, rep.SoakOverlapN = percentile(overlap, 0.95), len(overlap)
	rep.SoakBackupP95, rep.SoakBackupN = percentile(duringBackup, 0.95), len(duringBackup)
	rep.SoakCollectorP95, rep.SoakCollectorN = percentile(duringCollector, 0.95), len(duringCollector)

	errorsIn := func(phases ...phase) (fiveXX, busy int) {
		for _, x := range r.Samples {
			for _, p := range phases {
				if x.Phase != p {
					continue
				}
				if x.Status == 0 || x.Status >= 500 {
					fiveXX++
				}
				if x.Busy {
					busy++
				}
			}
		}
		return fiveXX, busy + r.ServerBusyLines
	}
	// swapUnknown is set when any sample a gate judged could not read
	// swapped memory, so that gate saw resident memory alone.
	peakIn := func(phases ...phase) (peak rssSample, swapUnknown bool) {
		for _, m := range r.RSS {
			for _, p := range phases {
				if iv, ok := r.Phases[p]; ok && m.At >= iv.From && m.At < iv.To {
					peak = higher(peak, m)
					swapUnknown = swapUnknown || m.SwapUnknown
				}
			}
		}
		return peak, swapUnknown
	}

	swapUnknown := false
	for _, m := range r.RSS {
		if m.Step != "" {
			rep.SetupPeak = higher(rep.SetupPeak, m)
		} else if m.At >= 0 {
			rep.LoadPeak = higher(rep.LoadPeak, m)
		}
		swapUnknown = swapUnknown || m.SwapUnknown
	}
	if !r.RSSAvailable {
		rep.NotTaken = append(rep.NotTaken, "resident memory over time: "+orUnknown(r.RSSError))
	}
	if swapUnknown {
		rep.NotTaken = append(rep.NotTaken, "swapped memory: the host does not report a process's swapped memory, so the memory gates judged resident memory alone")
	}
	if len(completions) == 0 {
		rep.NotTaken = append(rep.NotTaken, "scheduler cycle completion: "+orUnknown(r.HealthError))
	}
	pipelinesCounted := r.PipelinesUnobserved == "" && r.PipelineMarkers > 0
	switch {
	case r.PipelinesUnobserved != "":
		rep.NotTaken = append(rep.NotTaken, "full market pipeline count: "+r.PipelinesUnobserved)
	case r.PipelineMarkers == 0:
		rep.NotTaken = append(rep.NotTaken, "full market pipeline count: every globally admitted item is also quoted, so the fake Wiki cannot tell a pipeline from a Quote")
	}
	if representative && len(overlap) == 0 {
		rep.NotTaken = append(rep.NotTaken, "p95 latency during a scheduler cycle or backup: no soak request overlapped a scheduler cycle or a backup")
	}
	if r.Backup != nil && r.Backup.Err != "" {
		rep.NotTaken = append(rep.NotTaken, "backup overlap: flip journal backup failed: "+r.Backup.Err)
	}
	switch {
	case r.BackupUnobserved != "":
		rep.NotTaken = append(rep.NotTaken, "backup overlap: "+r.BackupUnobserved)
	case representative && r.Backup == nil:
		rep.NotTaken = append(rep.NotTaken, "backup overlap: no flip journal backup ran during the soak")
	}
	if r.ServerLogUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "database-busy lines in the server log: "+r.ServerLogUnobserved)
		rep.NotTaken = append(rep.NotTaken, "where slow requests spent their time: "+r.ServerLogUnobserved)
	} else if r.SlowRequestsUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "where slow requests spent their time: "+r.SlowRequestsUnobserved)
	} else {
		rep.Slow = summarizeSlow(r)
	}
	if r.ScorerLogUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "scheduler cycles in the scorer's log: "+r.ScorerLogUnobserved)
	}
	if r.CollectorUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "`flip collect` runs: "+r.CollectorUnobserved)
	}
	if r.RestartsUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "`flip-web` and `flip-scorer` restarts: "+r.RestartsUnobserved)
	}
	if resilience && r.IntegrityUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "journal integrity: "+r.IntegrityUnobserved)
	}
	if resilience && r.QuoteProbe != nil && r.QuoteProbe.Unobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "on-demand Quote probe: "+r.QuoteProbe.Unobserved)
	}
	logRead := r.ServerLogUnobserved == ""
	unread := ""
	if !logRead {
		unread = "; server log not read"
	}

	add := func(profile, name, threshold, observed string, v verdict) {
		rep.Gates = append(rep.Gates, gate{Profile: profile, Name: name, Threshold: threshold, Observed: observed, Verdict: v})
	}
	intended := func(phases ...phase) (total, unexpected int) {
		for _, x := range r.Samples {
			if x.Source == sourceAbusive {
				continue
			}
			for _, p := range phases {
				if x.Phase != p {
					continue
				}
				total++
				if !intendedSucceeded(x) {
					unexpected++
				}
				break
			}
		}
		return total, unexpected
	}
	if representative {
		total, unexpected := intended(phaseWarmup, phaseSoak)
		add(profileRepresentative, gateIntendedSuccess, "all 200", fmt.Sprintf("%d of %d unexpected statuses", unexpected, total), measured(total > 0, unexpected == 0))
		fiveXX, busy := errorsIn(phaseWarmup, phaseSoak)
		add(profileRepresentative, gateNo5xx, "0", strconv.Itoa(fiveXX), check(fiveXX == 0))
		add(profileRepresentative, gateNoBusy, "0", strconv.Itoa(busy)+unread, counted(logRead, busy))

		var peakSwapUnknown bool
		rep.Peak, peakSwapUnknown = peakIn(phaseWarmup, phaseSoak)
		soak := r.Phases[phaseSoak]
		soakSwapUnknown := false
		settled := 0
		boundaryWindow := min(r.TickInterval, (soak.To-soak.From)/2)
		hasEarly, hasLate := false, false
		for _, m := range r.RSS {
			if m.At < soak.From || m.At >= soak.To {
				continue
			}
			if rep.First == (rssSample{}) {
				rep.First = m
			}
			rep.Last = m
			busy := false
			for _, o := range overlaps {
				if m.At >= o.From && m.At < o.To+memorySettle {
					busy = true
					break
				}
			}
			if busy {
				continue
			}
			if settled == 0 {
				rep.GrowthFrom = m
			}
			rep.GrowthTo = m
			settled++
			soakSwapUnknown = soakSwapUnknown || m.SwapUnknown
			if m.At < soak.From+boundaryWindow {
				hasEarly = true
			}
			if m.At >= soak.To-boundaryWindow {
				hasLate = true
			}
		}
		switch {
		case !r.RSSAvailable:
			rep.GrowthUnmeasured = "resident memory over time unavailable: " + orUnknown(r.RSSError)
		case settled < 2 || !hasEarly || !hasLate:
			rep.GrowthUnmeasured = "no eligible soak sample near each end outside a scheduler cycle or the backup"
		case rep.GrowthFrom.total() <= 0:
			rep.GrowthUnmeasured = "no positive eligible soak baseline outside a scheduler cycle or the backup"
		default:
			rep.GrowthMeasured = true
		}
		if rep.GrowthMeasured {
			rep.Growth = float64(rep.GrowthTo.total()-rep.GrowthFrom.total()) / float64(rep.GrowthFrom.total())
		}
		growth := "not measured: " + rep.GrowthUnmeasured
		if rep.GrowthMeasured {
			growth = fmt.Sprintf("%+.1f%% (%s at %s -> %s at %s, outside scheduler cycles and the backup)%s", rep.Growth*100,
				mibString(rep.GrowthFrom.total()), rep.GrowthFrom.At.Round(time.Second), mibString(rep.GrowthTo.total()), rep.GrowthTo.At.Round(time.Second), residentAlone(soakSwapUnknown))
		}
		add(profileRepresentative, gateMemoryPeak, "<= 512 MiB", memoryString(rep.Peak)+residentAlone(peakSwapUnknown),
			measured(r.RSSAvailable && rep.Peak.total() > 0, rep.Peak.total() <= memoryLimitKiB))
		add(profileRepresentative, gateMemoryGrowth, "<= 10%", growth,
			measured(rep.GrowthMeasured, rep.Growth <= memoryGrowthMax))

		cyclesOK := true
		for _, d := range rep.CycleDurations {
			cyclesOK = cyclesOK && d >= 0 && d < r.TickInterval
		}
		for _, g := range rep.CompletionGaps {
			cyclesOK = cyclesOK && float64(g) <= missedBoundaryAt*float64(r.TickInterval)
		}
		unhealthy := 0
		for state, n := range r.HealthPolls {
			if state != "ok" {
				unhealthy += n
			}
		}
		cyclesOK = cyclesOK && unhealthy == 0 && r.HealthError == ""
		longest := time.Duration(0)
		for _, d := range rep.CycleDurations {
			longest = max(longest, d)
		}
		add(profileRepresentative, gateCycles, fmt.Sprintf("each < %s", r.TickInterval),
			fmt.Sprintf("%d completed, longest timed %s, %d non-ok health polls", len(completions), longest.Round(time.Millisecond), unhealthy),
			measured(len(completions) > 0, cyclesOK))
		add(profileRepresentative, gatePipelines, "0", fmt.Sprintf("%d of %d full pipelines", rep.AccountPipelines, rep.PipelineCount),
			measured(pipelinesCounted, rep.AccountPipelines == 0))
	}

	quoteProfile := profileRepresentative
	if resilience {
		quoteProfile = profileResilience
	}
	if representative || resilience {
		if quoteCount == 0 {
			rep.NotTaken = append(rep.NotTaken, "Quote quota: no intended Plugin Quotes were sent in the evaluated profile")
		}
		add(quoteProfile, gateQuoteQuota, "0 Quote 429s", fmt.Sprintf("%d of %d Quotes refused", rep.Quote429, quoteCount), measured(quoteCount > 0, rep.Quote429 == 0))
	}

	if resilience {
		total, unexpected := intended(phaseWarmup, phaseResilience, phaseRecovery)
		add(profileResilience, gateIntendedSuccess, "all 200; Recommendation 429 allowed during resilience", fmt.Sprintf("%d of %d unexpected statuses", unexpected, total), measured(total > 0, unexpected == 0))
		probe := r.QuoteProbe
		const quoteThreshold = "90/min, burst 30; intended Quote 200"
		switch {
		case probe == nil:
			add(profileResilience, gateQuoteProbe, quoteThreshold, "probe not run", verdictNotMeasured)
		case probe.Unobserved != "":
			add(profileResilience, gateQuoteProbe, quoteThreshold, probe.Unobserved, verdictNotMeasured)
		default:
			// The bucket starts full and refills continuously, so by any refusal
			// the limiter has admitted the burst plus one per elapsed refill; a
			// tolerance of one covers the request latency inside each time.
			allowed := func(at time.Duration) int { return quoteBurst + int(at/quoteRefill) }
			within := func(admitted int, at time.Duration) bool {
				d := admitted - allowed(at)
				return d >= -1 && d <= 1
			}
			retry, retryErr := strconv.Atoi(probe.RetryAfter)
			ok := probe.Err == "" && retryErr == nil && retry >= 1 && probe.IntendedStatus == 200 &&
				within(probe.BurstAdmitted, probe.BurstRefusedAt) &&
				within(probe.BurstAdmitted+probe.RefillAdmitted, probe.RefillRefusedAt)
			add(profileResilience, gateQuoteProbe, quoteThreshold,
				fmt.Sprintf("%d admitted before refusal at %s (want %d, Retry-After %q); %d admitted before refusal at %s (want %d); intended %d%s",
					probe.BurstAdmitted, probe.BurstRefusedAt.Round(time.Millisecond), allowed(probe.BurstRefusedAt), probe.RetryAfter,
					probe.BurstAdmitted+probe.RefillAdmitted, probe.RefillRefusedAt.Round(time.Millisecond), allowed(probe.RefillRefusedAt),
					probe.IntendedStatus, probeError(probe.Err)),
				measured(probe.Err != "" || probe.BurstRefusedAt <= quoteSlowBurst, ok))
		}
		bad, unexpected, indeterminate, unenforced := rateLimitBehavior(r.Samples)
		add(profileResilience, gate429, "429 with Retry-After; 60/min, burst 24",
			fmt.Sprintf("%d refused; %d malformed, %d refused within the allowance, %d indeterminate refusals after missing responses, %d admitted past it", rep.Resilience429, bad, unexpected, indeterminate, unenforced),
			check(rep.Resilience429 > 0 && bad == 0 && unexpected == 0 && unenforced == 0))
		var resSwapUnknown bool
		rep.ResiliencePeak, resSwapUnknown = peakIn(phaseResilience, phaseRecovery)
		add(profileResilience, gateResMemory, "<= 512 MiB", memoryString(rep.ResiliencePeak)+residentAlone(resSwapUnknown),
			measured(r.RSSAvailable && rep.ResiliencePeak.total() > 0, rep.ResiliencePeak.total() <= memoryLimitKiB))
		fiveXX, busy := errorsIn(phaseResilience, phaseRecovery)
		add(profileResilience, gateResErrors, "0", fmt.Sprintf("%d 5xx, %d busy%s", fiveXX, busy, unread), counted(logRead, fiveXX+busy))
		add(profileResilience, gateIntegrity, "PRAGMA integrity_check = ok", orUnknown(firstNonEmpty(r.Integrity, r.IntegrityUnobserved)),
			measured(r.Integrity != "", r.Integrity == "ok"))
	}

	// Latency gates come last in each profile, endpoint by endpoint, over
	// every request in the phase.
	for _, lp := range latencyPhases {
		if _, ok := r.Phases[lp.Phase]; !ok {
			continue
		}
		for _, e := range endpoints {
			var latencies []time.Duration
			mix := map[kind]int{}
			for _, x := range r.Samples {
				if x.Phase == lp.Phase && slices.Contains(e.Kinds, x.Kind) {
					latencies = append(latencies, x.Latency)
					mix[x.Kind]++
				}
			}
			n, p95 := len(latencies), percentile(latencies, 0.95)
			observed := fmt.Sprintf("%s over %d requests", msString(p95), n)
			if len(e.Kinds) > 1 {
				observed += " (" + mixList(mix) + ")"
			}
			if slices.Contains(e.Kinds, kindDecision) {
				if sent := rep.DecisionsAsRecommendations[lp.Phase]; sent > 0 {
					observed += fmt.Sprintf("; %d of %d planned Decisions went out as Recommendations", sent, rep.DecisionsPlanned[lp.Phase])
				}
			}
			add(lp.Profile, endpointGateName(lp.Phase, e.Path), fmt.Sprintf("<= %d ms", e.Budget.Milliseconds()), observed,
				measured(n >= endpointMinRequests, p95 <= e.Budget))
		}
	}
	return rep
}

func probeError(err string) string {
	if err == "" {
		return ""
	}
	return "; " + err
}

// rateLimitBehavior replays each Account's Recommendation requests through
// the documented token bucket, charging only what the server admitted, and
// judges every resilience answer against it: malformed is anything but 200
// or a 429 with Retry-After; unexpected is a refusal while the Account still
// had allowance even if every missing or busy response spent a token;
// indeterminate refusals could be explained by a request that timed out, or
// was answered busy at flip web's response deadline, after admission;
// unenforced is an admission past the allowance.
//
// The server charges a request at some unobserved moment between sending it
// and answering it, often seconds into a burst because the charge waits on
// the journal lock, which passes to waiters in no fixed order. Each verdict
// therefore takes the reading most favourable to the server. An admission is
// charged at its answer, or earlier only when the bucket is full, earliest
// answer first: waiting loses no refill until the bucket caps it, so this
// leaves the most tokens for every admission whatever order the server
// charged them in. Charging in send order instead would spend tokens on
// long-queued requests that the server gave to ones answered sooner. A
// refusal is judged when it was sent, allowing any admission sent before
// that refusal answered to have overtaken it, even one from a different
// traffic source. Admissions are charged as early as a token allows: the
// emptiest bucket the evidence permits.
func rateLimitBehavior(samples []sample) (malformed, unexpected, indeterminate, unenforced int) {
	byAccount := map[int][]sample{}
	for _, x := range samples {
		if x.Kind != kindRecommend {
			continue
		}
		byAccount[x.Account] = append(byAccount[x.Account], x)
		if x.Phase != phaseResilience || x.Status == 200 {
			continue
		}
		if n, err := strconv.Atoi(x.RetryAfter); x.Status != 429 || err != nil || n < 1 {
			malformed++
		}
	}
	for _, xs := range byAccount {
		// Each reading is trusted only for the verdicts it favours.
		u, _ := replayAllowance(xs, recommendBurst, false) // lazy: admissions
		_, strict := replayAllowance(xs, 1, false)         // eager: refusals
		_, possible := replayAllowance(xs, 1, true)        // timed-out requests may have spent tokens
		unenforced += u
		unexpected += possible
		indeterminate += strict - possible
	}
	return malformed, unexpected, indeterminate, unenforced
}

// tokenRounding absorbs float error in the replayed refill. Request ordering
// is handled through each request's send-to-answer window, not a numeric
// tolerance in token counts.
const tokenRounding = 1e-6

// replayAllowance runs one Account's admissions and refusals, in send order,
// through a bucket that starts full at the first request. Sent admissions
// are charged, earliest answer first, whenever the bucket holds chargeAt
// tokens, and each one still pending is charged at its answer.
func replayAllowance(xs []sample, chargeAt float64, possibleTimeoutCharges bool) (unenforced, unexpected int) {
	var admits, refusals []sample
	for _, x := range xs {
		switch x.Status {
		case 200:
			admits = append(admits, x)
		case 0, 503, 504:
			if possibleTimeoutCharges {
				admits = append(admits, x)
			}
		case 429:
			refusals = append(refusals, x)
		}
	}
	if len(admits)+len(refusals) == 0 {
		return 0, 0
	}
	bySend := func(ys []sample) {
		sort.SliceStable(ys, func(i, j int) bool { return ys[i].At < ys[j].At })
	}
	bySend(admits)
	bySend(refusals)

	// pending holds admissions sent but not yet charged, earliest answer first.
	var pending []sample
	tokens, now := recommendBurst, time.Duration(math.MaxInt64)
	if len(admits) > 0 {
		now = admits[0].At
	}
	if len(refusals) > 0 {
		now = min(now, refusals[0].At)
	}
	for len(admits) > 0 || len(refusals) > 0 || len(pending) > 0 {
		next := time.Duration(math.MaxInt64)
		if len(admits) > 0 {
			next = admits[0].At
		}
		if len(refusals) > 0 {
			next = min(next, refusals[0].At)
		}
		if len(pending) > 0 {
			next = min(next, pending[0].At+pending[0].Latency)
			if tokens < chargeAt-tokenRounding {
				next = min(next, now+time.Duration(math.Ceil((chargeAt-tokens)/recommendRate*float64(time.Second))))
			}
		}
		if next > now {
			tokens = math.Min(recommendBurst, tokens+(next-now).Seconds()*recommendRate)
			now = next
		}
		for len(admits) > 0 && admits[0].At <= now {
			x := admits[0]
			admits = admits[1:]
			i := sort.Search(len(pending), func(i int) bool { return pending[i].At+pending[i].Latency > x.At+x.Latency })
			pending = append(pending[:i], append([]sample{x}, pending[i:]...)...)
		}
		for len(pending) > 0 && tokens >= chargeAt-tokenRounding {
			pending, tokens = pending[1:], tokens-1
		}
		// Charged at its answer; without a whole token, the server admitted it
		// past the allowance.
		for len(pending) > 0 && pending[0].At+pending[0].Latency <= now {
			if pending[0].Phase == phaseResilience && tokens < 1-tokenRounding {
				unenforced++
			}
			pending, tokens = pending[1:], tokens-1
		}
		for len(refusals) > 0 && refusals[0].At <= now {
			x := refusals[0]
			refusals = refusals[1:]
			left := tokens
			for _, future := range admits {
				if future.At > x.At+x.Latency {
					break
				}
				left--
			}
			if x.Phase == phaseResilience && len(pending) == 0 && left >= 1-tokenRounding {
				unexpected++
			}
		}
	}
	return unenforced, unexpected
}

func measured(taken, ok bool) verdict {
	if !taken {
		return verdictNotMeasured
	}
	return check(ok)
}

// counted judges a count that must be zero. A zero from evidence missing a
// source is not measured, but any count seen is a failure either way.
func counted(complete bool, n int) verdict { return measured(complete || n > 0, n == 0) }

func orUnknown(s string) string {
	if s == "" {
		return "not taken"
	}
	return s
}

func msString(d time.Duration) string {
	return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
}

func mibString(kib int64) string { return fmt.Sprintf("%.1f MiB", float64(kib)/1024) }

// higher is whichever sample holds more resident plus swapped memory,
// keeping the earlier on a tie.
func higher(peak, m rssSample) rssSample {
	if m.total() > peak.total() {
		return m
	}
	return peak
}

// memoryString shows a sample's sum and both its parts.
func memoryString(m rssSample) string {
	if m.SwapUnknown {
		return fmt.Sprintf("%s (%s resident + unknown swapped)", mibString(m.total()), mibString(m.KiB))
	}
	return fmt.Sprintf("%s (%s resident + %s swapped)", mibString(m.total()), mibString(m.KiB), mibString(m.SwapKiB))
}

func residentAlone(swapUnknown bool) string {
	if swapUnknown {
		return "; swapped memory unknown, judged on resident memory alone"
	}
	return ""
}

// intendedSucceeded reports whether an intended request got the answer its
// gate wants: 200, or a 429 for a Recommendation sent beside resilience's
// abusive stream, which shares its Account's allowance.
func intendedSucceeded(x sample) bool {
	return x.Status == 200 || (x.Phase == phaseResilience && x.Kind == kindRecommend && x.Status == 429)
}

// unexpectedStatus reports whether a gate counts x's status against the run:
// no response or a 5xx from any request, or any other failure of an intended
// one. An abusive request's 429 is the limiter working.
func unexpectedStatus(x sample) bool {
	if x.Status == 0 || x.Status >= 500 {
		return true
	}
	return x.Source != sourceAbusive && !intendedSucceeded(x)
}

// answer is one status and the error code its body carried.
type answer struct {
	Status int
	Code   string
}

// statusMinute is one request type's unexpected statuses in one minute of
// the load, from Minute minutes after load start, and the phases they fell in.
type statusMinute struct {
	Kind     kind
	Minute   int
	Phases   []phase
	Statuses map[answer]int
}

// unexpectedByMinute groups the unexpected statuses by request type, then
// minute.
func unexpectedByMinute(samples []sample) []statusMinute {
	type key struct {
		k      kind
		minute int
	}
	byKey := map[key]*statusMinute{}
	for _, x := range samples {
		if !unexpectedStatus(x) {
			continue
		}
		k := key{x.Kind, int(x.At / time.Minute)}
		m := byKey[k]
		if m == nil {
			m = &statusMinute{Kind: k.k, Minute: k.minute, Statuses: map[answer]int{}}
			byKey[k] = m
		}
		if !slices.Contains(m.Phases, x.Phase) {
			m.Phases = append(m.Phases, x.Phase)
		}
		m.Statuses[answer{x.Status, x.Code}]++
	}
	out := make([]statusMinute, 0, len(byKey))
	for _, m := range byKey {
		slices.SortFunc(m.Phases, func(a, b phase) int { return slices.Index(phaseOrder, a) - slices.Index(phaseOrder, b) })
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b statusMinute) int {
		if a.Kind != b.Kind {
			return strings.Compare(string(a.Kind), string(b.Kind))
		}
		return a.Minute - b.Minute
	})
	return out
}
