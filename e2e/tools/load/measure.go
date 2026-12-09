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
	phaseWarmup phase = "warm-up"
	phaseSoak   phase = "soak"
)

var phaseOrder = []phase{phaseWarmup, phaseSoak}

// The gate thresholds. They are the release criteria, not tunables.
const (
	memoryLimitKiB   = 512 * 1024
	memoryGrowthMax  = 0.10
	missedBoundaryAt = 1.5 // completion gap, in intervals, that means a dropped tick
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

func endpointGateName(path string) string {
	return fmt.Sprintf("p95 latency, soak, %s", path)
}

const (
	gateNo5xx           = "unexpected 5xx"
	gateNoBusy          = "surfaced database-busy errors"
	gateIntendedSuccess = "intended requests succeed"
	gateMemoryPeak      = "peak resident plus swapped memory"
	gateMemoryGrowth    = "post-warm-up memory growth"
	gateCycles          = "scheduler cycles finish before the next boundary"
	gatePipelines       = "Account-triggered full pipelines"
	gateQuoteQuota      = "Quote quota admits intended Plugin traffic"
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
	Peak, SetupPeak, LoadPeak rssSample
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
	Quote429         int

	// DecisionsPlanned counts each phase's planned Decisions, and
	// DecisionsAsRecommendations those sent as Recommendations because
	// their Account had no advice with an item yet.
	DecisionsPlanned, DecisionsAsRecommendations map[phase]int

	// Slow is the soak's slow requests by endpoint path, from the server
	// log.
	Slow map[string]slowSummary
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
		GrowthUnmeasured: "no soak in this run",

		DecisionsPlanned:           map[phase]int{},
		DecisionsAsRecommendations: map[phase]int{},
	}
	_, soakRan := r.Phases[phaseSoak]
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
		if x.Kind == kindQuote {
			quoteCount++
			if x.Status == 429 {
				rep.Quote429++
			}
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
	if soakRan && len(overlap) == 0 {
		rep.NotTaken = append(rep.NotTaken, "p95 latency during a scheduler cycle or backup: no soak request overlapped a scheduler cycle or a backup")
	}
	if r.Backup != nil && r.Backup.Err != "" {
		rep.NotTaken = append(rep.NotTaken, "backup overlap: flip journal backup failed: "+r.Backup.Err)
	}
	switch {
	case r.BackupUnobserved != "":
		rep.NotTaken = append(rep.NotTaken, "backup overlap: "+r.BackupUnobserved)
	case soakRan && r.Backup == nil:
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
	if r.IntegrityUnobserved != "" {
		rep.NotTaken = append(rep.NotTaken, "journal integrity: "+r.IntegrityUnobserved)
	}
	logRead := r.ServerLogUnobserved == ""
	unread := ""
	if !logRead {
		unread = "; server log not read"
	}

	add := func(name, threshold, observed string, v verdict) {
		rep.Gates = append(rep.Gates, gate{Name: name, Threshold: threshold, Observed: observed, Verdict: v})
	}
	if soakRan {
		total, unexpected := 0, 0
		for _, x := range r.Samples {
			total++
			if unexpectedStatus(x) {
				unexpected++
			}
		}
		add(gateIntendedSuccess, "all 200", fmt.Sprintf("%d of %d unexpected statuses", unexpected, total), measured(total > 0, unexpected == 0))
		fiveXX, busy := errorsIn(phaseWarmup, phaseSoak)
		add(gateNo5xx, "0", strconv.Itoa(fiveXX), check(fiveXX == 0))
		add(gateNoBusy, "0", strconv.Itoa(busy)+unread, counted(logRead, busy))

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
		add(gateMemoryPeak, "<= 512 MiB", memoryString(rep.Peak)+residentAlone(peakSwapUnknown),
			measured(r.RSSAvailable && rep.Peak.total() > 0, rep.Peak.total() <= memoryLimitKiB))
		add(gateMemoryGrowth, "<= 10%", growth,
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
		add(gateCycles, fmt.Sprintf("each < %s", r.TickInterval),
			fmt.Sprintf("%d completed, longest timed %s, %d non-ok health polls", len(completions), longest.Round(time.Millisecond), unhealthy),
			measured(len(completions) > 0, cyclesOK))
		add(gatePipelines, "0", fmt.Sprintf("%d of %d full pipelines", rep.AccountPipelines, rep.PipelineCount),
			measured(pipelinesCounted, rep.AccountPipelines == 0))
		if quoteCount == 0 {
			rep.NotTaken = append(rep.NotTaken, "Quote quota: no Plugin Quotes were sent")
		}
		add(gateQuoteQuota, "0 Quote 429s", fmt.Sprintf("%d of %d Quotes refused", rep.Quote429, quoteCount), measured(quoteCount > 0, rep.Quote429 == 0))
		add(gateIntegrity, "PRAGMA integrity_check = ok", orUnknown(firstNonEmpty(r.Integrity, r.IntegrityUnobserved)),
			measured(r.Integrity != "", r.Integrity == "ok"))

		// Latency gates come last, endpoint by endpoint, over every soak
		// request.
		for _, e := range endpoints {
			var latencies []time.Duration
			mix := map[kind]int{}
			for _, x := range r.Samples {
				if x.Phase == phaseSoak && slices.Contains(e.Kinds, x.Kind) {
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
				if sent := rep.DecisionsAsRecommendations[phaseSoak]; sent > 0 {
					observed += fmt.Sprintf("; %d of %d planned Decisions went out as Recommendations", sent, rep.DecisionsPlanned[phaseSoak])
				}
			}
			add(endpointGateName(e.Path), fmt.Sprintf("<= %d ms", e.Budget.Milliseconds()), observed,
				measured(n >= endpointMinRequests, p95 <= e.Budget))
		}
	}
	return rep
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

// unexpectedStatus reports whether a gate counts x's status against the run:
// every planned request is one a Plugin sends, so anything but 200 is.
func unexpectedStatus(x sample) bool { return x.Status != 200 }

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
