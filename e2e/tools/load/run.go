package main

// run.go drives one load rehearsal: set up the Accounts, wait for the first
// shared Market Snapshot, send the planned traffic phase by phase while
// sampling memory and the administrator health detail, overlap a backup with
// a scheduler cycle during the soak, then gather everything evaluate needs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type runOptions struct {
	Root        string
	FlipBin     string
	Accounts    int
	TickSeconds int
	Profile     string // "all", "representative" or "resilience"

	// RemoteURL is a running host to load instead of a local deployment;
	// SSH and AccountsFile serve only a remote run.
	RemoteURL    string
	SSH          string
	AccountsFile string

	// WikiCorpus and MarketDB scale a local deployment's market up from the
	// e2e corpus: a corpus directory in testdata/wiki's layout, and a
	// market.db whose five_minute history is shifted to the run's present
	// (market.go). Empty selects the e2e corpus and an empty market.db.
	WikiCorpus string
	MarketDB   string

	Warmup, Soak, Resilience, Recovery time.Duration
	Representative, Abusive            shape

	HealthEvery, MemoryEvery time.Duration
	Keep                     bool
	Log                      io.Writer
}

type runOutput struct {
	Options       runOptions
	Started       time.Time
	Results       results
	Report        report
	Deployment    string
	Host          hostInfo
	DistinctAddrs bool
	QuotePool     int
	OnDemandPool  bool
	SetupTook     time.Duration
	Statuses      map[phase]map[kind]map[int]int
}

// remoteQuoteItems bounds the distinct items a remote run quotes, since each
// item outside the Market Snapshot costs the host a real Wiki fetch.
const remoteQuoteItems = 40

func openTarget(opts runOptions, log io.Writer) (target, error) {
	if opts.RemoteURL != "" {
		return newRemote(opts.RemoteURL, opts.SSH, opts.AccountsFile)
	}
	return startDeployment(deployOptions{
		Root: opts.Root, FlipBin: opts.FlipBin, TickSeconds: opts.TickSeconds,
		WikiCorpus: opts.WikiCorpus, MarketDB: opts.MarketDB, Keep: opts.Keep, Log: log,
	})
}

// runRehearsal runs once against the target opts name. Cancelling ctx ends
// the run early through the same unwind as an error, so every session it
// opened is still signed out.
func runRehearsal(ctx context.Context, opts runOptions) (*runOutput, error) {
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	tg, err := openTarget(opts, opts.Log)
	if err != nil {
		return nil, err
	}
	defer tg.stop(opts.Keep)
	return rehearseOn(ctx, tg, opts)
}

func rehearseOn(ctx context.Context, tg target, opts runOptions) (*runOutput, error) {
	log := opts.Log
	out := &runOutput{Options: opts, Started: time.Now().UTC()}
	out.Deployment, out.Host = tg.describe(), tg.host()
	// interrupted replaces err once ctx is cancelled, since what failed then
	// is only the cancellation showing through.
	interrupted := func(err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted after %s", time.Since(out.Started).Round(time.Second))
		}
		return err
	}

	ips := make([]net.IP, opts.Accounts)
	if tg.loopbackSources() {
		ips, out.DistinctAddrs = sourceAddresses(opts.Accounts)
	}
	setupStart := time.Now()
	// Memory is sampled from here, so the report can show what setup's
	// password hashing and item quoting cost the server apart from the load.
	memory := newMemoryLog(tg.memory)
	memory.setStep(setupProvision)
	stop := make(chan struct{})
	var monitors sync.WaitGroup
	defer func() {
		select {
		case <-stop:
		default:
			close(stop)
			monitors.Wait()
		}
	}()
	monitors.Add(1)
	go func() {
		defer monitors.Done()
		memory.sample(opts.MemoryEvery, stop)
	}()
	creds, err := tg.testAccounts(opts.Accounts)
	if err != nil {
		return nil, err
	}
	runID := newUUID()[:8]
	accounts := make([]*account, opts.Accounts)
	for i := range accounts {
		if accounts[i], err = newAccount(i, ips[i], tg.baseURL(), tg.rootCAs(), runID); err != nil {
			return nil, err
		}
	}
	defer signOut(accounts, log)
	memory.setStep(setupSignIn)
	fmt.Fprintf(log, "signing in %d Test Accounts, each with two Linked devices and the load's preferences\n", len(accounts))
	// The per-address sign-in and authorize budgets pace setup, not this.
	if err := parallel(accounts, 4, func(a *account) error {
		for _, step := range []func() error{
			func() error { return a.login(creds[a.idx]) },
			a.setPreferences,
			func() error { return a.connect(0) },
			func() error { return a.connect(1) },
			a.detect,
			a.seedHistory,
		} {
			if err := step(); err != nil {
				return fmt.Errorf("Account %d: %w", a.idx, err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	r := results{TickInterval: time.Duration(opts.TickSeconds) * time.Second, Phases: map[phase]interval{}, HealthPolls: map[string]int{}}
	memory.setStep(setupAdmin)
	admin, release, err := tg.administrator(accounts)
	memory.setStep(setupSnapshot)
	var firstTick *healthDetail
	switch {
	case errors.Is(err, errNoAdministrator):
		r.HealthError = err.Error()
		fmt.Fprintf(log, "scheduler cycles will not be measured: %v\n", err)
		if err := waitForHealthy(ctx, accounts[0], 2*time.Minute); err != nil {
			return nil, interrupted(err)
		}
	case err != nil:
		return nil, err
	default:
		defer func() {
			if err := release(); err != nil {
				fmt.Fprintf(log, "log the administrator out: %v\n", err)
			}
		}()
		fmt.Fprintf(log, "waiting for the first shared Market Snapshot\n")
		h, err := waitForSnapshot(ctx, admin, time.Duration(2*opts.TickSeconds)*time.Second+2*time.Minute)
		if err != nil {
			return nil, interrupted(err)
		}
		firstTick = &h
	}

	memory.setStep(setupQuotePool)
	wiki := tg.wiki()
	var pool []int
	markerSet := map[int]bool{}
	if wiki != nil {
		pool, markerSet, out.OnDemandPool = localQuotePool(wiki)
	} else {
		r.PipelinesUnobserved = "the remote host's Wiki traffic is not visible to the harness"
		candidates, err := capturedItemIDs(opts.Root)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(log, "finding which of %d items the Market Snapshot holds\n", len(candidates))
		if pool, out.OnDemandPool, err = classifyQuoteItems(accounts, candidates, remoteQuoteItems); err != nil {
			return nil, err
		}
	}
	r.PipelineMarkers = len(markerSet)
	memory.endStep()
	out.SetupTook = time.Since(setupStart)
	out.QuotePool = len(pool)
	for _, a := range accounts {
		a.quotePool = append(slices.Clone(pool[a.idx%len(pool):]), pool[:a.idx%len(pool)]...)
	}

	var schedule []event
	at := time.Duration(0)
	// Server log timestamps are from the host clock. Take this immediately
	// before t0 so slow requests can be placed on the harness's schedule even
	// when the host's wall clock is skewed.
	hostClockOffset, hostClockErr := tg.hostClockOffset()
	t0 := memory.beginLoad()
	r.LoadStarted = t0.UTC()
	r.HostClockOffset = hostClockOffset
	wallPhase := time.Duration(t0.UnixNano())
	addPhase := func(p phase, length time.Duration, s shape) {
		if length <= 0 {
			return
		}
		r.Phases[p] = interval{From: at, To: at + length}
		schedule = append(schedule, plan(s, at, at+length, wallPhase)...)
		at += length
	}
	warm := opts.Representative
	warm.ColdQuotes = false
	switch opts.Profile {
	case "representative":
		addPhase(phaseWarmup, opts.Warmup, opts.Representative)
		addPhase(phaseSoak, opts.Soak, warm)
	case "resilience":
		addPhase(phaseWarmup, opts.Warmup, opts.Representative)
		addPhase(phaseResilience, opts.Resilience, opts.Abusive)
		addPhase(phaseRecovery, opts.Recovery, warm)
	default:
		addPhase(phaseWarmup, opts.Warmup, opts.Representative)
		addPhase(phaseSoak, opts.Soak, warm)
		addPhase(phaseResilience, opts.Resilience, opts.Abusive)
		addPhase(phaseRecovery, opts.Recovery, warm)
	}
	for p, iv := range r.Phases {
		fmt.Fprintf(log, "%-10s %s - %s\n", p, iv.From, iv.To)
	}

	var mu sync.Mutex
	if firstTick != nil {
		monitors.Add(1)
		go func() {
			defer monitors.Done()
			last := *firstTick.TickCompletedAtMs
			every(opts.HealthEvery, stop, func() {
				h, err := twice(func() (healthDetail, error) { return adminHealth(admin) })
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					r.HealthError = err.Error()
					return
				}
				r.HealthPolls[h.Scheduler]++
				if h.TickStartedAtMs == nil || h.TickCompletedAtMs == nil {
					r.HealthError = "administrator health omitted scheduler tick timing"
					return
				}
				if *h.TickCompletedAtMs != last {
					last = *h.TickCompletedAtMs
					r.Completions = append(r.Completions, completion{
						At: time.Since(t0), StartedAt: time.UnixMilli(*h.TickStartedAtMs).Sub(t0),
						CompletedAt: time.UnixMilli(last).Sub(t0), Scheduler: h.Scheduler,
					})
				}
			})
		}()
	}

	// The soak's backup starts with the first scheduler cycle after the soak
	// begins, so the two contend: the one the fake Wiki sees start, or the
	// one the scheduler's ticker is due to start. Failing both, two thirds in.
	var backupDone sync.WaitGroup
	if soak, ok := r.Phases[phaseSoak]; ok {
		backupDone.Add(1)
		go func() {
			defer backupDone.Done()
			startAt := soak.From + (soak.To-soak.From)*2/3
			if wiki == nil && firstTick != nil {
				if next := nextCycleStart(time.UnixMilli(*firstTick.TickStartedAtMs).Sub(t0), r.TickInterval, soak.From); next < soak.To {
					startAt = next
				}
			}
			for time.Since(t0) < startAt {
				if ctx.Err() != nil {
					return
				}
				if wiki != nil && slices.ContainsFunc(wiki.pipelines(markerSet, t0, 5*time.Second), func(p pipeline) bool { return p.Start >= soak.From }) {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			b := &backupRun{Start: time.Since(t0)}
			line, err := tg.backup()
			b.End, b.Line = time.Since(t0), line
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, errNeedsSSH) {
				r.BackupUnobserved = err.Error()
				return
			}
			if err != nil {
				b.Err = strings.TrimSuffix(fmt.Sprintf("%v: %s", err, line), ": ")
			}
			fmt.Fprintf(log, "backup at %s took %s: %s\n", b.Start.Round(time.Second), (b.End - b.Start).Round(time.Millisecond), firstNonEmpty(b.Err, line))
			r.Backup = b
		}()
	}

	fmt.Fprintf(log, "sending %d planned requests over %s\n", len(schedule), at)
	byIndex := map[int]*account{}
	for _, a := range accounts {
		byIndex[a.idx] = a
	}
	inflight := make(chan struct{}, 2048)
	var requests sync.WaitGroup
	out.Statuses = map[phase]map[kind]map[int]int{}
	nextReport := time.Minute
dispatch:
	for _, e := range schedule {
		if ctx.Err() != nil {
			break
		}
		if wait := time.Until(t0.Add(e.At)); wait > 0 {
			select {
			case <-ctx.Done():
				break dispatch
			case <-time.After(wait):
			}
		}
		if e.At >= nextReport {
			fmt.Fprintf(log, "  %s elapsed\n", nextReport)
			nextReport += time.Minute
		}
		inflight <- struct{}{}
		requests.Add(1)
		go func(e event) {
			defer func() { <-inflight; requests.Done() }()
			a := byIndex[e.Account]
			req, k, err := a.request(e)
			start := time.Now()
			x := startedSample(e, k, t0, start, r.Phases)
			if err == nil {
				var resp response
				resp, err = a.do(a.plugin, req)
				x.Latency = time.Since(start)
				x.Status, x.RetryAfter = resp.status, resp.header.Get("Retry-After")
				x.Busy = isBusy(string(resp.body))
				if resp.status != http.StatusOK {
					x.Code = errorCode(resp.body)
				}
				if k == kindRecommend && resp.status == http.StatusOK {
					a.remember(resp.body)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			r.Samples = append(r.Samples, x)
			if out.Statuses[x.Phase] == nil {
				out.Statuses[x.Phase] = map[kind]map[int]int{}
			}
			if out.Statuses[x.Phase][k] == nil {
				out.Statuses[x.Phase][k] = map[int]int{}
			}
			out.Statuses[x.Phase][k][x.Status]++
		}(e)
	}
	requests.Wait()
	backupDone.Wait()
	close(stop)
	monitors.Wait()
	if ctx.Err() != nil {
		return nil, interrupted(nil)
	}
	r.RSS, r.RSSAvailable, r.RSSError = memory.result()
	r.RSSMissed = memory.missedSamples()

	r.ObservedUntil = time.Since(t0)
	if wiki != nil {
		r.Pipelines = wiki.pipelines(markerSet, t0, 5*time.Second)
		r.WikiRequests = wiki.requestCounts()
	}
	if log, err := tg.serverLog(); err != nil {
		r.ServerLogUnobserved = err.Error()
	} else {
		r.ServerBusyLines = countBusy(log)
		if hostClockErr != nil {
			r.SlowRequestsUnobserved = hostClockErr.Error()
		} else {
			r.SlowRequests = slowRequests(log)
		}
	}
	// Scorer log timestamps are the host's, placed through the same offset.
	if hostClockErr != nil {
		r.ScorerLogUnobserved = hostClockErr.Error()
	} else if r.ScorerCycles, err = tg.scorerCycles(); err != nil {
		r.ScorerLogUnobserved = err.Error()
	}
	// Read after the load, so a run that started near its end has ended or
	// is marked still running.
	if hostClockErr != nil {
		r.CollectorUnobserved = hostClockErr.Error()
	} else if r.CollectorRuns, err = tg.collectorRuns(); err != nil {
		r.CollectorUnobserved = err.Error()
	}
	if hostClockErr != nil {
		r.RestartsUnobserved = hostClockErr.Error()
	} else if r.UnitRestarts, err = tg.unitRestarts(); err != nil {
		r.RestartsUnobserved = err.Error()
	}
	if _, ok := r.Phases[phaseResilience]; ok {
		switch r.Integrity, err = tg.integrity(); {
		case errors.Is(err, errNeedsSSH):
			r.Integrity, r.IntegrityUnobserved = "", err.Error()
		case err != nil:
			r.Integrity = firstNonEmpty(r.Integrity, "integrity check failed to run: "+err.Error())
		}
		r.QuoteProbe = runQuoteProbe(accounts, out.OnDemandPool)
	}
	sort.Slice(r.Samples, func(i, j int) bool { return r.Samples[i].At < r.Samples[j].At })
	out.Results, out.Report = r, evaluate(r)
	return out, nil
}

// startedSample assigns the phase at the request's actual start, which may
// cross a boundary after its planned event time when dispatch falls behind.
func startedSample(e event, k kind, loadStarted, start time.Time, phases map[phase]interval) sample {
	at := start.Sub(loadStarted)
	x := sample{At: at, Planned: e.Kind, Kind: k, Source: e.Source, Account: e.Account}
	x.Phase, _ = phaseAt(at, phases)
	if e.Source == sourceAbusive {
		x.Batch = e.Seq/30 + 1
	}
	return x
}

// phaseAt is the phase holding at, from load start. Anything after the
// schedule ends belongs to the last phase: dispatch may start a planned
// request late. Before load starts is no phase.
func phaseAt(at time.Duration, phases map[phase]interval) (phase, bool) {
	if at < 0 {
		return "", false
	}
	lastPhase, lastEnd := phaseRecovery, time.Duration(-1)
	for p, iv := range phases {
		if iv.To > lastEnd {
			lastPhase, lastEnd = p, iv.To
		}
		if at >= iv.From && at < iv.To {
			return p, true
		}
	}
	return lastPhase, true
}

// memoryLog records the server's resident and swapped memory from the start
// of setup.
// Samples taken before load begins carry the setup step they fell in and a
// negative offset from load start, so no load phase, and no memory gate,
// sees them. Each setup step also ends with a sample, so a setup shorter
// than the sampling period still shows every step.
type memoryLog struct {
	read func() (rssSample, error)
	now  func() time.Time

	mu          sync.Mutex
	step        string
	loadStarted time.Time
	taken       []takenRSS
	missed      []takenRSS // mem unread; reason says why
	available   bool
	err         string
}

type takenRSS struct {
	at     time.Time
	mem    rssSample
	step   string
	reason string
}

// newMemoryLog samples through read, which fills in only the memory fields.
func newMemoryLog(read func() (rssSample, error)) *memoryLog {
	return &memoryLog{read: read, now: time.Now}
}

// setStep ends the current setup step, if any, and starts the next.
func (m *memoryLog) setStep(next string) {
	m.endStep()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.step = next
}

// endStep samples the current setup step as it ends. Like periodic samples,
// it retries a transient read error, and an exhausted retry is a read
// failure (readFailed).
func (m *memoryLog) endStep() {
	taken := m.capture()
	if taken.step == "" {
		return
	}
	if mem, err := retryMemory(m.read); err == nil {
		m.record(taken, mem)
	} else {
		m.readFailed(taken, err)
	}
}

// beginLoad follows the last endStep and establishes the load boundary with
// the same lock used to timestamp samples.
func (m *memoryLog) beginLoad() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadStarted, m.step = m.now(), ""
	return m.loadStarted
}

func (m *memoryLog) capture() takenRSS {
	m.mu.Lock()
	defer m.mu.Unlock()
	return takenRSS{at: m.now(), step: m.step}
}

func (m *memoryLog) record(taken takenRSS, mem rssSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	taken.mem = mem
	m.taken = append(m.taken, taken)
}

func (m *memoryLog) sampleOnce() {
	taken, err := retryMemory(func() (takenRSS, error) {
		taken := m.capture()
		var err error
		taken.mem, err = m.read()
		return taken, err
	})
	if err == nil {
		m.record(taken, taken.mem)
	} else {
		m.readFailed(taken, err)
	}
}

// readFailed handles a read that failed even when retried. A unit
// restarting through both reads had no process to read, so the sample is
// marked missed and memory stays available: a deploy can land in any run, and
// would otherwise void every memory gate. Any other failure makes memory
// unavailable, because the omitted sample could have held the peak.
func (m *memoryLog) readFailed(taken takenRSS, err *memoryReadFailure) {
	if !err.restartExplainsBoth() {
		m.recordReadFailure(err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	taken.reason = err.Error()
	m.missed = append(m.missed, taken)
}

// recordReadFailure makes memory unavailable for the rest of a run. A later
// successful read cannot fill the missing interval, which might contain a
// peak, so it must not make the measurement available again.
func (m *memoryLog) recordReadFailure(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == "" {
		m.err = "could not read the server's resident set: " + err.Error()
	}
	m.available = false
}

// sample reads memory every period until stop. A first read that fails
// for any reason but a restart leaves the record unavailable without
// sampling, as the target cannot read memory at all.
func (m *memoryLog) sample(period time.Duration, stop <-chan struct{}) {
	if _, err := retryMemory(m.read); err != nil && !err.restartExplainsBoth() {
		m.recordReadFailure(err)
		return
	}
	m.mu.Lock()
	if m.err == "" {
		m.available = true
	}
	m.mu.Unlock()
	every(period, stop, m.sampleOnce)
}

// result counts each sample from load start, in the order taken.
func (m *memoryLog) result() (samples []rssSample, available bool, err string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	taken := slices.SortedStableFunc(slices.Values(m.taken), func(a, b takenRSS) int { return a.at.Compare(b.at) })
	for _, t := range taken {
		x := t.mem
		x.At, x.Step = t.at.Sub(m.loadStarted), t.step
		samples = append(samples, x)
	}
	return samples, m.available, m.err
}

// missedSamples are the samples a restart cost, from load start, in the
// order taken.
func (m *memoryLog) missedSamples() []missedSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []missedSample
	for _, t := range slices.SortedStableFunc(slices.Values(m.missed), func(a, b takenRSS) int { return a.at.Compare(b.at) }) {
		out = append(out, missedSample{At: t.at.Sub(m.loadStarted), Step: t.step, Reason: t.reason})
	}
	return out
}

// nextCycleStart is when the scheduler starts its first cycle at or after
// after, given one cycle seen starting at seen. Its ticker runs from the
// server's start, so cycles begin a whole number of intervals apart.
func nextCycleStart(seen, interval, after time.Duration) time.Duration {
	if seen >= after {
		return seen
	}
	return seen + (after-seen+interval-1)/interval*interval
}

// signOut ends every session the run opened for its Test Accounts, including
// those of a setup that stopped partway.
func signOut(accounts []*account, log io.Writer) {
	_ = parallel(accounts, 4, func(a *account) error {
		if a.userID == "" {
			return nil
		}
		if err := a.signOutEverywhere(); err != nil {
			fmt.Fprintf(log, "sign Account %d out: %v\n", a.idx, err)
		}
		return nil
	})
}

type healthDetail struct {
	Scheduler         string `json:"scheduler"`
	LastScoredAtMs    *int64 `json:"last_scored_at_ms"`
	TickStartedAtMs   *int64 `json:"tick_started_at_ms"`
	TickCompletedAtMs *int64 `json:"tick_completed_at_ms"`
}

func adminHealth(a *account) (healthDetail, error) {
	req, _ := http.NewRequest(http.MethodGet, a.base+"/health", nil)
	r, err := a.do(a.browser, req)
	if err != nil {
		return healthDetail{}, err
	}
	var body struct {
		Admin *healthDetail `json:"admin"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		return healthDetail{}, fmt.Errorf("GET /health = %d %s", r.status, r.body)
	}
	if body.Admin == nil {
		return healthDetail{}, errors.New("GET /health carried no administrator detail")
	}
	return *body.Admin, nil
}

// waitForHealthy waits for public health to answer 200, which needs every
// configured tier's Market Snapshot, when no administrator detail is there
// to say more.
func waitForHealthy(ctx context.Context, a *account, timeout time.Duration) error {
	err := poll(ctx, timeout, func() (bool, string) {
		req, _ := http.NewRequest(http.MethodGet, a.base+"/health", nil)
		r, err := a.do(a.plugin, req)
		return err == nil && r.status == http.StatusOK, fmt.Sprintf("%d %s %v", r.status, r.body, err)
	})
	if err != nil {
		return fmt.Errorf("public health was not ok: %w", err)
	}
	return nil
}

// waitForSnapshot waits for the scheduler's first scored tick and returns its
// health detail so monitoring can ignore that setup tick.
func waitForSnapshot(ctx context.Context, admin *account, timeout time.Duration) (healthDetail, error) {
	var h healthDetail
	err := poll(ctx, timeout, func() (bool, string) {
		var err error
		h, err = adminHealth(admin)
		return err == nil && h.Scheduler == "ok" && h.LastScoredAtMs != nil && h.TickStartedAtMs != nil && h.TickCompletedAtMs != nil,
			fmt.Sprintf("health %+v %v", h, err)
	})
	if err != nil {
		return healthDetail{}, fmt.Errorf("no Market Snapshot: %w", err)
	}
	return h, nil
}

// poll checks once a second until check is done, timeout passes or ctx is
// cancelled; last describes the latest check for the timeout error.
func poll(ctx context.Context, timeout time.Duration, check func() (done bool, last string)) error {
	deadline := time.Now().Add(timeout)
	var last string
	for ctx.Err() == nil && time.Now().Before(deadline) {
		var done bool
		if done, last = check(); done {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("not within %s (last: %s)", timeout, last)
}

// twice retries one monitor read, so a single network blip during a remote
// run is not reported as the server failing.
func twice[T any](read func() (T, error)) (T, error) {
	v, err := read()
	if err != nil {
		time.Sleep(time.Second)
		v, err = read()
	}
	return v, err
}

// memoryReadFailure retains both attempts so a vanished status file counts
// as a missed sample only when a restart is confirmed on either read.
type memoryReadFailure struct{ first, second error }

func (e *memoryReadFailure) Error() string {
	return fmt.Sprintf("first read: %v; retry: %v", e.first, e.second)
}

func (e *memoryReadFailure) restartExplainsBoth() bool {
	firstRestart := errors.Is(e.first, errUnitRestarting)
	secondRestart := errors.Is(e.second, errUnitRestarting)
	return (firstRestart || secondRestart) &&
		(firstRestart || errors.Is(e.first, errUnitExited)) &&
		(secondRestart || errors.Is(e.second, errUnitExited))
}

func retryMemory[T any](read func() (T, error)) (T, *memoryReadFailure) {
	v, first := read()
	if first == nil {
		return v, nil
	}
	time.Sleep(time.Second)
	v, second := read()
	if second == nil {
		return v, nil
	}
	return v, &memoryReadFailure{first: first, second: second}
}

func every(period time.Duration, stop <-chan struct{}, f func()) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	f()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			f()
		}
	}
}

// parallel runs f over items, at most n at once, and returns the first error.
func parallel[T any](items []T, n int, f func(T) error) error {
	sem := make(chan struct{}, n)
	errs := make(chan error, len(items))
	var wg sync.WaitGroup
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(it T) {
			defer func() { <-sem; wg.Done() }()
			errs <- f(it)
		}(it)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
