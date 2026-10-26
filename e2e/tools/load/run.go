package main

// run.go drives one load rehearsal: set up the Accounts, wait for the first
// shared Market Snapshot, send the planned traffic phase by phase while
// sampling memory and the administrator health detail, overlap a backup with
// a scheduler cycle during the soak, then gather everything evaluate needs.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"
)

type runOptions struct {
	Root        string
	FlipBin     string
	Accounts    int
	TickSeconds int
	Profile     string // "all", "representative" or "resilience"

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
	BaseURL       string
	FlipBin       string
	DistinctAddrs bool
	QuotePool     int
	SetupTook     time.Duration
	WikiRequests  map[string]int
	Statuses      map[phase]map[kind]map[int]int
}

func runRehearsal(opts runOptions) (*runOutput, error) {
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	out := &runOutput{Options: opts, Started: time.Now().UTC()}
	ips, distinct := sourceAddresses(opts.Accounts)
	out.DistinctAddrs = distinct
	// Registration mail is budgeted at three per hour per address.
	if !distinct && opts.Accounts > 3 {
		return nil, fmt.Errorf("%w: %d Accounts cannot register from one address (three registrations per hour); "+
			"run on Linux, or alias loopback addresses (macOS: sudo ifconfig lo0 alias 127.0.0.N up for N = 2..%d), or pass -accounts 3",
			errNoSourceAddresses, opts.Accounts, opts.Accounts+1)
	}

	d, err := startDeployment(deployOptions{Root: opts.Root, FlipBin: opts.FlipBin, TickSeconds: opts.TickSeconds, Keep: opts.Keep, Log: log})
	if err != nil {
		return nil, err
	}
	defer d.stop(opts.Keep)
	out.BaseURL, out.FlipBin = d.BaseURL, d.FlipBin
	if d.ServerPID == 0 {
		fmt.Fprintf(log, "could not find the flip web process; resident memory will not be measured\n")
	}

	setupStart := time.Now()
	runID := newUUID()[:8]
	accounts := make([]*account, opts.Accounts)
	for i := range accounts {
		if accounts[i], err = newAccount(i, ips[i], d.BaseURL, d.CertFile, runID); err != nil {
			return nil, err
		}
	}
	fmt.Fprintf(log, "setting up %d Accounts, each with two Linked devices\n", len(accounts))
	// The QA deployment has two SMTP send slots. Registration is the only
	// mail-producing step here, so keep setup within that production limit.
	if err := parallel(accounts, 2, func(a *account) error {
		for _, step := range []func() error{
			func() error { return a.register(d) },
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
	admin := accounts[0]
	if err := d.grantAdministrator(admin.userID); err != nil {
		return nil, fmt.Errorf("grant the administrator role: %w", err)
	}
	kit, err := d.prepareBackup()
	if err != nil {
		return nil, fmt.Errorf("prepare the backup: %w", err)
	}
	fmt.Fprintf(log, "waiting for the first shared Market Snapshot\n")
	firstTick, err := waitForSnapshot(admin, time.Duration(2*opts.TickSeconds)*time.Second+2*time.Minute)
	if err != nil {
		return nil, err
	}
	out.SetupTook = time.Since(setupStart)

	// Every item the first tick fetched is globally admitted. Quotes use the
	// others, so a request for an admitted item can only be a pipeline.
	admitted := d.Wiki.timeseriesItemsSince(time.Time{})
	var pool, markers []int
	for _, id := range d.Wiki.itemIDs {
		if admitted[id] {
			markers = append(markers, id)
		} else {
			pool = append(pool, id)
		}
	}
	onDemandPool := len(pool) > 0
	if len(pool) == 0 && len(markers) > 1 {
		pool, markers = markers[1:], markers[:1]
	}
	if len(pool) == 0 {
		pool, markers = slices.Clone(d.Wiki.itemIDs), nil
	}
	markerSet := map[int]bool{}
	for _, id := range markers {
		markerSet[id] = true
	}
	out.QuotePool = len(pool)
	for _, a := range accounts {
		a.quotePool = append(slices.Clone(pool[a.idx%len(pool):]), pool[:a.idx%len(pool)]...)
	}

	r := results{TickInterval: time.Duration(opts.TickSeconds) * time.Second, Phases: map[phase]interval{}, PipelineMarkers: len(markers), HealthPolls: map[string]int{}}
	var schedule []event
	at := time.Duration(0)
	t0 := time.Now()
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
	phaseOf := func(at time.Duration) phase {
		for p, iv := range r.Phases {
			if at >= iv.From && at < iv.To {
				return p
			}
		}
		return phaseRecovery
	}
	for p, iv := range r.Phases {
		fmt.Fprintf(log, "%-10s %s - %s\n", p, iv.From, iv.To)
	}

	var mu sync.Mutex
	stop := make(chan struct{})
	var monitors sync.WaitGroup
	monitors.Add(2)
	go func() {
		defer monitors.Done()
		r.RSSAvailable = d.ServerPID != 0
		if d.ServerPID == 0 {
			r.RSSError = "the flip web process was not found under the QA launcher"
			return
		}
		every(opts.MemoryEvery, stop, func() {
			kib, err := residentKiB(d.ServerPID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				r.RSSAvailable, r.RSSError = false, "ps could not read the server's resident set: "+err.Error()
				return
			}
			r.RSS = append(r.RSS, rssSample{At: time.Since(t0), KiB: kib})
		})
	}()
	go func() {
		defer monitors.Done()
		last := *firstTick.TickCompletedAtMs
		every(opts.HealthEvery, stop, func() {
			h, err := adminHealth(admin)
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

	// The soak's backup starts with the first scheduler cycle seen after the
	// soak begins, so the two contend; failing that, two thirds in.
	var backupDone sync.WaitGroup
	if soak, ok := r.Phases[phaseSoak]; ok {
		backupDone.Add(1)
		go func() {
			defer backupDone.Done()
			fallback := soak.From + (soak.To-soak.From)*2/3
			for time.Since(t0) < fallback {
				if slices.ContainsFunc(d.Wiki.pipelines(markerSet, t0, 5*time.Second), func(p pipeline) bool { return p.Start >= soak.From }) {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			b := &backupRun{Start: time.Since(t0)}
			line, err := d.backup(kit)
			b.End, b.Line = time.Since(t0), line
			if err != nil {
				b.Err = fmt.Sprintf("%v: %s", err, line)
			}
			fmt.Fprintf(log, "backup at %s took %s: %s\n", b.Start.Round(time.Second), (b.End - b.Start).Round(time.Millisecond), line)
			mu.Lock()
			r.Backup = b
			mu.Unlock()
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
	for _, e := range schedule {
		if wait := time.Until(t0.Add(e.At)); wait > 0 {
			time.Sleep(wait)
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
			x := sample{Phase: phaseOf(e.At), Source: e.Source, Account: e.Account}
			if e.Source == sourceAbusive {
				x.Batch = e.Seq/30 + 1
			}
			req, k, err := a.request(e)
			x.Kind = k
			x.At = time.Since(t0)
			if err == nil {
				start := time.Now()
				var resp response
				resp, err = a.do(a.plugin, req)
				x.Latency = time.Since(start)
				x.Status, x.RetryAfter = resp.status, resp.header.Get("Retry-After")
				x.Busy = isBusy(string(resp.body))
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

	r.ObservedUntil = time.Since(t0)
	r.Pipelines = d.Wiki.pipelines(markerSet, t0, 5*time.Second)
	r.WikiRequests = d.Wiki.requestCounts()
	r.ServerBusyLines = d.busyLines()
	if _, ok := r.Phases[phaseResilience]; ok {
		if r.Integrity, err = d.integrity(); err != nil {
			r.Integrity = "integrity check failed to run: " + err.Error()
		}
		r.QuoteProbe = runQuoteProbe(accounts, onDemandPool)
	}
	sort.Slice(r.Samples, func(i, j int) bool { return r.Samples[i].At < r.Samples[j].At })
	out.Results, out.Report, out.WikiRequests = r, evaluate(r), r.WikiRequests
	return out, nil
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

// waitForSnapshot waits for the scheduler's first scored tick and returns its
// health detail so monitoring can ignore that setup tick.
func waitForSnapshot(admin *account, timeout time.Duration) (healthDetail, error) {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		h, err := adminHealth(admin)
		if err == nil && h.Scheduler == "ok" && h.LastScoredAtMs != nil && h.TickCompletedAtMs != nil {
			return h, nil
		}
		last = fmt.Sprintf("%+v %v", h, err)
		time.Sleep(time.Second)
	}
	return healthDetail{}, fmt.Errorf("no Market Snapshot within %s (last health: %s)", timeout, last)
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
