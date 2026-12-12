package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSetupHost answers just enough of the sign-in, linking,
// detection and seeding routes for setup to finish, and counts sign-outs
// everywhere.
func fakeSetupHost(t *testing.T) (srv *httptest.Server, signOuts *atomic.Int64) {
	t.Helper()
	signOuts = &atomic.Int64{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/csrf":
			fmt.Fprint(w, `{"csrf_token":"csrf"}`)
		case "/api/auth/login":
		case "/api/me":
			fmt.Fprint(w, `{"user":{"user_id":"u"}}`)
		case "/api/auth/authorize":
			// The state doubles as the request id, so approval can echo it.
			fmt.Fprintf(w, `{"request_id":%q}`, r.URL.Query().Get("state"))
		case "/api/auth/authorize/approve":
			var id string
			fmt.Sscanf(readBody(r), `{"request_id":%q}`, &id)
			w.Header().Set("Location", "http://127.0.0.1/callback?code=code&state="+id)
			w.WriteHeader(http.StatusSeeOther)
		case "/api/auth/token":
			fmt.Fprint(w, `{"access_token":"access","refresh_token":"refresh","expires_in":3600}`)
		case "/api/character-detections":
			fmt.Fprint(w, `{"outcome":"assigned","character":{"character_id":"c"}}`)
		case "/api/characters/c/offer-observations":
		case "/api/characters/c/slots":
			fmt.Fprint(w, `{"character_id":"c","slots":[]}`)
		case "/api/me/sign-out-everywhere":
			signOuts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, signOuts
}

func readBody(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

// fakeTarget is a host with Test Accounts and nothing else to observe.
type fakeTarget struct{ url string }

func (f fakeTarget) baseURL() string         { return f.url }
func (f fakeTarget) rootCAs() *x509.CertPool { return nil }
func (f fakeTarget) loopbackSources() bool   { return false }
func (f fakeTarget) describe() string        { return "fake" }
func (f fakeTarget) testAccounts(n int) ([]credential, error) {
	return make([]credential, n), nil
}
func (f fakeTarget) administrator([]*account) (*account, func() error, error) {
	return nil, nil, errNoAdministrator
}
func (f fakeTarget) wiki() *shiftedWiki         { return nil }
func (f fakeTarget) memory() (rssSample, error) { return rssSample{}, errNeedsSSH }
func (f fakeTarget) serverLog() (string, error) { return "", errNeedsSSH }
func (f fakeTarget) scorerCycles() ([]scorerCycle, error) {
	return nil, errNeedsSSH
}
func (f fakeTarget) hostClockOffset() (time.Duration, error) {
	return 0, errNeedsSSH
}
func (f fakeTarget) collectorRuns() ([]collectorRun, error) { return nil, errNeedsSSH }
func (f fakeTarget) unitRestarts() ([]unitRestart, error)   { return nil, errNeedsSSH }
func (f fakeTarget) backup() (string, error)                { return "", errNeedsSSH }
func (f fakeTarget) integrity() (string, error)             { return "", errNeedsSSH }
func (f fakeTarget) host() hostInfo                         { return hostInfo{} }
func (f fakeTarget) stop(bool)                              {}

// TestAnInterruptedRunStillSignsEveryAccountOut: an interrupt ends the run
// before any load, and the Test Accounts it signed in are signed out, so a
// rerun is not refused at the session cap.
func TestAnInterruptedRunStillSignsEveryAccountOut(t *testing.T) {
	srv, signOuts := fakeSetupHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := defaultOptions()
	opts.Accounts, opts.Log = 2, io.Discard
	_, err := rehearseOn(ctx, fakeTarget{srv.URL}, opts)
	if err == nil || !strings.Contains(err.Error(), "interrupted after") {
		t.Fatalf("rehearseOn = %v, want the interrupt", err)
	}
	if got := signOuts.Load(); got != 2 {
		t.Errorf("signed out %d Accounts, want 2", got)
	}
}

// TestAgeUploadsEachEarlierRunBeforeTheLoad: -age gives each Test Account
// one evidence batch per earlier run, oldest first and a day apart, all
// dated before the run began.
func TestAgeUploadsEachEarlierRunBeforeTheLoad(t *testing.T) {
	setup, _ := fakeSetupHost(t)
	var mu sync.Mutex
	var batches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/characters/c/offer-observations" {
			mu.Lock()
			batches = append(batches, readBody(r))
			mu.Unlock()
			return
		}
		setup.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := defaultOptions()
	opts.Accounts, opts.Age, opts.Log = 1, 3, io.Discard
	began := time.Now().UnixMilli()
	_, _ = rehearseOn(ctx, fakeTarget{srv.URL}, opts)

	var firstPosted []int64
	for _, b := range batches {
		var batch struct {
			BatchID string `json:"batch_id"`
			Offers  []struct {
				PostedAtMs int64 `json:"posted_at_ms"`
			} `json:"offers"`
			Observations []struct {
				Kind string `json:"kind"`
			} `json:"observations"`
		}
		if err := json.Unmarshal([]byte(b), &batch); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(batch.BatchID, "-age-") {
			continue
		}
		progress := 0
		for _, o := range batch.Observations {
			if o.Kind != "departed" {
				progress++
			}
		}
		if len(batch.Offers) != 22 || progress != 33 {
			t.Errorf("batch %s: %d Offers and %d progress Observations, want 22 and 33", batch.BatchID, len(batch.Offers), progress)
		}
		for _, o := range batch.Offers {
			if o.PostedAtMs >= began {
				t.Errorf("batch %s posts an Offer at %d, not before the run began at %d", batch.BatchID, o.PostedAtMs, began)
			}
		}
		firstPosted = append(firstPosted, batch.Offers[0].PostedAtMs)
	}
	if len(firstPosted) != 3 {
		t.Fatalf("%d aged batches, want 3", len(firstPosted))
	}
	for i := 1; i < len(firstPosted); i++ {
		if gap := time.Duration(firstPosted[i]-firstPosted[i-1]) * time.Millisecond; gap.Round(time.Hour) != 24*time.Hour {
			t.Errorf("run %d starts %s after run %d, want a day", i, gap, i-1)
		}
	}
}

func TestLocalOnlyOptionsRefuseARemoteRun(t *testing.T) {
	for name, set := range map[string]func(*runOptions){
		"-age":    func(o *runOptions) { o.Age = 1 },
		"-config": func(o *runOptions) { o.ConfigFile = "config.yaml" },
	} {
		o := defaultOptions()
		o.RemoteURL, o.Root = "https://flip.example", t.TempDir()
		set(&o)
		if err := o.validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s with -url: validate = %v, want it refused", name, err)
		}
	}
}

func TestNextCycleStartFollowsTheSchedulerTicker(t *testing.T) {
	for _, c := range []struct {
		name              string
		seen, after, want time.Duration
	}{
		{"seen before the soak", -40 * s, 600 * s, 860 * s},
		{"on a boundary", -40 * s, 560 * s, 560 * s},
		{"seen after the soak began", 700 * s, 600 * s, 700 * s},
	} {
		if got := nextCycleStart(c.seen, 300*s, c.after); got != c.want {
			t.Errorf("%s: nextCycleStart = %s, want %s", c.name, got, c.want)
		}
	}
}

func TestDelayedRequestUsesItsStartPhaseForGateAndRequestCount(t *testing.T) {
	r := baseline()
	for i := 0; i < 19; i++ {
		r.Samples = append(r.Samples, sample{At: 100*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(10)})
	}
	loadStarted := time.Date(2026, 10, 31, 14, 0, 0, 0, time.UTC)
	e := event{At: 99 * s, Kind: kindTaxConfig, Source: sourceTaxConfig}
	x := startedSample(e, kindTaxConfig, loadStarted, loadStarted.Add(100*s), r.Phases)
	x.Status, x.Latency = 200, ms(900)
	r.Samples = append(r.Samples, x)
	// Two slow requests put the nearest-rank p95 above the endpoint budget.
	r.Samples = append(r.Samples, sample{At: 120 * s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(900)})
	rep := evaluate(r)
	if x.At != 100*s || x.Phase != phaseSoak {
		t.Errorf("delayed request = %+v, want a soak request at the boundary", x)
	}
	if g := endpointGate(t, rep, taxConfigEndpoint); g.Verdict != verdictFail || g.Observed != "900.0 ms over 21 requests" {
		t.Errorf("soak tax-config gate = %s (%s), want FAIL at 900ms over 21 requests", g.Verdict, g.Observed)
	}
	if got := rep.ByKind[phaseSoak][kindTaxConfig].N; got != 21 {
		t.Errorf("soak tax-config count = %d, want 21", got)
	}
}

func TestRequestDelayedPastSoakEndStaysInSoakGateAndCounts(t *testing.T) {
	r := baseline()
	r.Samples = nil
	for i := 0; i < 18; i++ {
		r.Samples = append(r.Samples, sample{At: 680*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(10)})
	}
	r.Samples = append(r.Samples, sample{At: 698 * s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(900)})
	loadStarted := time.Date(2026, 10, 31, 14, 0, 0, 0, time.UTC)
	e := event{At: 699 * s, Kind: kindTaxConfig, Source: sourceTaxConfig}
	x := startedSample(e, kindTaxConfig, loadStarted, loadStarted.Add(701*s), r.Phases)
	x.Status, x.Latency = 200, ms(900)
	r.Samples = append(r.Samples, x)

	rep := evaluate(r)
	if x.At != 701*s || x.Phase != phaseSoak {
		t.Errorf("delayed request = %+v, want a soak request after its scheduled end", x)
	}
	if g := endpointGate(t, rep, taxConfigEndpoint); g.Verdict != verdictFail || g.Observed != "900.0 ms over 20 requests" {
		t.Errorf("soak tax-config gate = %s (%s), want FAIL at 900ms over 20 requests", g.Verdict, g.Observed)
	}
	if got := rep.ByKind[phaseSoak][kindTaxConfig].N; got != 20 {
		t.Errorf("soak tax-config count = %d, want 20", got)
	}
}

func TestMemoryLogMarksSetupSamplesBeforeLoad(t *testing.T) {
	clock := time.Date(2026, 10, 27, 14, 0, 0, 0, time.UTC)
	rss := int64(100)
	m := newMemoryLog(func() (rssSample, error) { rss += 100; return rssSample{KiB: rss, SwapKiB: 7}, nil })
	m.now = func() time.Time { return clock }

	m.setStep(setupSignIn)
	m.record(m.capture(), rssSample{KiB: 150})
	clock = clock.Add(20 * s)
	m.setStep(setupQuotePool) // ends sign-in with a sample: 200
	clock = clock.Add(300 * time.Millisecond)
	m.endStep() // ends quoting with a sample: 300
	clock = clock.Add(100 * time.Millisecond)
	m.beginLoad()
	clock = clock.Add(10 * s)
	m.record(m.capture(), rssSample{KiB: 250, SwapUnknown: true})

	want := []rssSample{
		{At: -20400 * time.Millisecond, KiB: 150, Step: setupSignIn},
		{At: -400 * time.Millisecond, KiB: 200, SwapKiB: 7, Step: setupSignIn},
		{At: -100 * time.Millisecond, KiB: 300, SwapKiB: 7, Step: setupQuotePool},
		{At: 10 * s, KiB: 250, SwapUnknown: true},
	}
	if got, _, _ := m.result(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("samples = %v, want %v", got, want)
	}
}

func TestMemoryLogKeepsPreReadStepAndTimeAcrossBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		boundary   func(*memoryLog)
		loadOffset time.Duration
	}{
		{"setup step", func(m *memoryLog) { m.setStep(setupQuotePool) }, 20 * s},
		{"load start", func(m *memoryLog) { m.beginLoad() }, 10 * s},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 10, 27, 14, 0, 0, 0, time.UTC)
			var clock atomic.Int64
			clock.Store(start.UnixNano())
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			m := newMemoryLog(func() (rssSample, error) {
				blocked := false
				once.Do(func() { blocked = true; close(entered) })
				if blocked {
					<-release
				}
				return rssSample{KiB: 600_000}, nil
			})
			m.now = func() time.Time { return time.Unix(0, clock.Load()) }
			m.setStep(setupSignIn)
			done := make(chan struct{})
			go func() { m.sampleOnce(); close(done) }()
			<-entered
			clock.Store(start.Add(10 * s).UnixNano())
			tc.boundary(m)
			if tc.name == "setup step" {
				clock.Store(start.Add(tc.loadOffset).UnixNano())
				m.beginLoad()
			}
			close(release)
			<-done
			samples, _, _ := m.result()
			var captured rssSample
			for _, sample := range samples {
				if sample.KiB == 600_000 {
					captured = sample
					break
				}
			}
			if captured.Step != setupSignIn || captured.At != -tc.loadOffset {
				t.Errorf("blocked read = %+v, want %s at -%s", captured, setupSignIn, tc.loadOffset)
			}
			r := baseline()
			r.RSS = []rssSample{captured, {At: s, KiB: 100_000}}
			if peak := evaluate(r).Peak.total(); peak != 100_000 {
				t.Errorf("load gate peak = %d KiB, want 100000", peak)
			}
		})
	}
}

// TestAFailedReadLeavesMemoryUnavailable: a read that cannot reach one of
// the two processes records no sample, and the record is unavailable, so
// the memory gates are not measured rather than judged on a smaller sum.
func TestAFailedReadLeavesMemoryUnavailable(t *testing.T) {
	var reads atomic.Int64
	m := newMemoryLog(func() (rssSample, error) {
		if reads.Add(1) == 1 {
			return bothProcesses(processMemory{KiB: 100}, processMemory{KiB: 200}), nil
		}
		return rssSample{}, errors.New("flip scorer: no such process")
	})
	m.beginLoad()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.sample(time.Hour, stop); close(done) }()
	deadline := time.Now().Add(10 * s)
	for {
		samples, available, msg := m.result()
		if msg != "" {
			if available || len(samples) != 0 || !strings.Contains(msg, "flip scorer: no such process") {
				t.Errorf("result = %v, %t, %q; want no sample, unavailable, and the scorer named", samples, available, msg)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the failed read was never recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	<-done
}

// TestAReadDuringARestartIsMarkedMissed: a unit restarting through both of
// a sample's reads costs that one sample, which the record marks, and memory
// stays available for the samples either side of it, in setup and under load.
func TestAReadDuringARestartIsMarkedMissed(t *testing.T) {
	restarting := fmt.Errorf("flip-web has no main process: %w (activating)", errUnitRestarting)
	var reads atomic.Int64
	m := newMemoryLog(func() (rssSample, error) {
		switch reads.Add(1) {
		case 1, 2, 4, 5:
			return rssSample{}, restarting
		}
		return bothProcesses(processMemory{KiB: 100}, processMemory{KiB: 200}), nil
	})
	m.setStep(setupProvision)
	m.endStep() // both reads find flip-web restarting
	m.beginLoad()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.sample(10*time.Millisecond, stop); close(done) }()
	deadline := time.Now().Add(10 * s)
	for reads.Load() < 7 { // the initial read, a periodic sample missed over two reads, then one taken
		if time.Now().After(deadline) {
			t.Fatal("later periodic reads did not succeed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	<-done

	samples, available, msg := m.result()
	if !available || msg != "" || len(samples) == 0 {
		t.Errorf("result = %v, available %t, %q; want later samples and memory available", samples, available, msg)
	}
	missed := m.missedSamples()
	if len(missed) != 2 || missed[0].Step != setupProvision || missed[0].At >= 0 || missed[1].Step != "" || missed[1].At < 0 ||
		!strings.Contains(missed[1].Reason, "flip-web has no main process") {
		t.Errorf("missed = %+v, want the setup boundary's and one under load, naming flip-web", missed)
	}
}

// A mixed pair of read failures is not evidence that a unit restarted
// through the entire sample, regardless of which read saw the restart.
func TestMixedMemoryReadErrorsLeaveGatesUnavailable(t *testing.T) {
	restarting := fmt.Errorf("flip-web has no main process: %w", errUnitRestarting)
	ordinary := errors.New("flip-scorer: permission denied")
	for _, tc := range []struct {
		name string
		errs [2]error
	}{
		{"read error then restart", [2]error{ordinary, restarting}},
		{"restart then read error", [2]error{restarting, ordinary}},
	} {
		for _, phase := range []string{"setup", "periodic"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				reads := 0
				m := newMemoryLog(func() (rssSample, error) {
					reads++
					return rssSample{}, tc.errs[(reads-1)%2]
				})
				if phase == "setup" {
					m.setStep(setupProvision)
					m.endStep()
				} else {
					m.sampleOnce()
				}
				_, available, msg := m.result()
				if available || len(m.missedSamples()) != 0 || !strings.Contains(msg, ordinary.Error()) || !strings.Contains(msg, restarting.Error()) {
					t.Errorf("available=%t, missed=%+v, error=%q; want unavailable with both errors", available, m.missedSamples(), msg)
				}
			})
		}
	}
}

func TestProcessExitCandidateNeedsAConfirmedRestart(t *testing.T) {
	restarting := fmt.Errorf("flip-scorer: %w", errUnitRestarting)
	exited := fmt.Errorf("flip-scorer: %w", errUnitExited)
	ordinary := errors.New("flip-scorer: permission denied")
	for _, tc := range []struct {
		name   string
		errs   [2]error
		missed bool
	}{
		{"exit then restart", [2]error{exited, restarting}, true},
		{"restart then exit", [2]error{restarting, exited}, true},
		{"exit twice", [2]error{exited, exited}, false},
		{"exit then read error", [2]error{exited, ordinary}, false},
		{"read error then exit", [2]error{ordinary, exited}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := &memoryReadFailure{first: tc.errs[0], second: tc.errs[1]}
			if got := failure.restartExplainsBoth(); got != tc.missed {
				t.Errorf("restartExplainsBoth(%v, %v) = %t, want %t", tc.errs[0], tc.errs[1], got, tc.missed)
			}
		})
	}
}

func TestMixedStartupMemoryErrorsStopSampling(t *testing.T) {
	restarting := fmt.Errorf("flip-web has no main process: %w", errUnitRestarting)
	ordinary := errors.New("flip-scorer: permission denied")
	for _, errs := range [][2]error{{ordinary, restarting}, {restarting, ordinary}} {
		reads := 0
		m := newMemoryLog(func() (rssSample, error) {
			reads++
			return rssSample{}, errs[reads-1]
		})
		m.sample(time.Hour, make(chan struct{}))
		_, available, msg := m.result()
		if reads != 2 || available || len(m.missedSamples()) != 0 || !strings.Contains(msg, ordinary.Error()) || !strings.Contains(msg, restarting.Error()) {
			t.Errorf("errors=%v: reads=%d, available=%t, missed=%+v, error=%q; want unavailable after two reads", errs, reads, available, m.missedSamples(), msg)
		}
	}
}

// TestMemoryLogKeepsSetupBoundaryFailure checks that a failure which happens
// only while closing a setup step is not hidden by later periodic reads.
func TestMemoryLogKeepsSetupBoundaryFailure(t *testing.T) {
	var reads atomic.Int64
	m := newMemoryLog(func() (rssSample, error) {
		if reads.Add(1) <= 2 {
			return rssSample{}, errors.New("flip scorer: no such process")
		}
		return bothProcesses(processMemory{KiB: 100}, processMemory{KiB: 200}), nil
	})
	m.setStep(setupProvision)
	m.endStep() // retries twice, and both setup-boundary reads fail.

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.sample(time.Hour, stop); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for reads.Load() < 4 { // initial read, then the immediate periodic read.
		if time.Now().After(deadline) {
			t.Fatal("later periodic reads did not succeed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	<-done

	_, available, msg := m.result()
	if available || !strings.Contains(msg, "flip scorer: no such process") {
		t.Errorf("result = available %t, error %q; want unavailable setup-boundary failure", available, msg)
	}
}

func TestParseProcStatusReadsResidentAndSwappedMemory(t *testing.T) {
	status := "Name:\tflip\nVmPeak:\t 1500000 kB\nVmRSS:\t  459776 kB\nRssAnon:\t  400000 kB\nVmSwap:\t  197468 kB\nThreads:\t12\n"
	got, err := parseProcStatus(status)
	if want := (processMemory{KiB: 459776, SwapKiB: 197468}); err != nil || got != want {
		t.Errorf("parseProcStatus = %+v, %v; want %+v", got, err, want)
	}

	got, err = parseProcStatus("VmRSS:\t 1000 kB\n")
	if want := (processMemory{KiB: 1000, SwapUnknown: true}); err != nil || got != want {
		t.Errorf("no VmSwap = %+v, %v; want %+v", got, err, want)
	}

	for _, bad := range []string{"", "Name:\tflip\n", "VmRSS:\t 1000 MB\n", "VmRSS:\t many kB\n"} {
		if _, err := parseProcStatus(bad); err == nil {
			t.Errorf("parseProcStatus(%q) did not fail", bad)
		}
	}
}
