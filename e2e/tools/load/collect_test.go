package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// journalEntry is one line of `journalctl -o json` for the collector unit.
func journalEntry(at time.Time, messageID, result string) string {
	line := fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","MESSAGE_ID":"%s","UNIT":"flip-collect.service","MESSAGE":"systemd says so"`, at.UnixMicro(), messageID)
	if result != "" {
		line += fmt.Sprintf(`,"JOB_RESULT":"%s"`, result)
	}
	return line + "}"
}

// TestCollectorRunsPairEachStartWithItsEnd: a run is a start job's beginning
// and its end, whether it succeeded or failed. An end whose start came before
// the journal was read from is no run, and a start with no end is a run still
// going when read.
func TestCollectorRunsPairEachStartWithItsEnd(t *testing.T) {
	at := time.Date(2026, 10, 31, 3, 46, 0, 0, time.UTC)
	journal := strings.Join([]string{
		journalEntry(at.Add(-50*s), unitStarted, "done"),
		journalEntry(at.Add(1*s), unitStarting, ""),
		journalEntry(at.Add(1*s+ms(41_250)), unitStarted, "done"),
		journalEntry(at.Add(301*s), unitStarting, ""),
		journalEntry(at.Add(305*s), unitFailed, "failed"),
		journalEntry(at.Add(601*s), unitStarting, ""),
		"",
	}, "\n")
	got, err := collectorRunsFrom(journal)
	if err != nil {
		t.Fatal(err)
	}
	want := []collectorRun{
		{Start: at.Add(1 * s), End: at.Add(1*s + ms(41_250)), Result: "done"},
		{Start: at.Add(301 * s), End: at.Add(305 * s), Result: "failed"},
		{Start: at.Add(601 * s)},
	}
	if !slices.EqualFunc(got, want, func(a, b collectorRun) bool {
		return a.Start.Equal(b.Start) && a.End.Equal(b.End) && a.Result == b.Result
	}) {
		t.Errorf("collectorRunsFrom = %+v, want %+v", got, want)
	}
}

func TestCollectorRunsRefuseAnUnreadableJournal(t *testing.T) {
	if _, err := collectorRunsFrom("-- Boot 1 --\n"); err == nil {
		t.Error("collectorRunsFrom read a line that is not journal JSON")
	}
	if got, err := collectorRunsFrom(""); err != nil || len(got) != 0 {
		t.Errorf("collectorRunsFrom(no entries) = %+v, %v, want none", got, err)
	}
}

// TestRemoteCollectorRunsIncludeARunStartedBeforeSSH: SSH can open while a
// collector run is in progress. Reading one full collector timeout back keeps
// its start job, so collectorSpans can retain the portion that overlaps load.
func TestRemoteCollectorRunsIncludeARunStartedBeforeSSH(t *testing.T) {
	sshOpened := time.Date(2026, 10, 31, 3, 39, 0, 0, time.UTC)
	started := sshOpened.Add(-90 * s)
	ended := sshOpened.Add(150 * s)
	journal := strings.Join([]string{
		journalEntry(started, unitStarting, ""),
		journalEntry(ended, unitStarted, "done"),
	}, "\n")
	var query string
	remote := &remote{
		started: sshOpened.Unix(),
		run: func(script string) (string, error) {
			query = script
			return journal, nil
		},
	}
	runs, err := remote.collectorRuns()
	if err != nil {
		t.Fatal(err)
	}
	if want := collectorJournal(sshOpened.Add(-collectorTimeout).Unix()); query != want {
		t.Errorf("collector journal query = %q, want %q", query, want)
	}

	r := collectorBaseline()
	r.LoadStarted = sshOpened.Add(30 * s)
	r.HostClockOffset = 0
	r.CollectorRuns = runs
	rep := evaluate(r)
	if len(rep.CollectorRuns) != 1 || rep.CollectorRuns[0].From != -120*s || rep.CollectorRuns[0].To != 120*s {
		t.Fatalf("collector runs in the load = %+v, want the run from -2m to 2m", rep.CollectorRuns)
	}
	if rep.SoakCollectorN != 21 {
		t.Errorf("collector requests = %d, want the soak's first 21", rep.SoakCollectorN)
	}
}

// collectorBaseline is the baseline soak with one collector run, on a host
// clock 2 s ahead of the harness, from 520 s to 530 s into the load, where
// the soak is otherwise quiet.
func collectorBaseline() results {
	r := baseline()
	r.LoadStarted = time.Date(2026, 10, 31, 3, 40, 0, 0, time.UTC)
	r.HostClockOffset = 2 * s
	host := r.LoadStarted.Add(r.HostClockOffset)
	r.CollectorRuns = []collectorRun{
		// Before setup's end and after the load, so no load request saw them.
		{Start: host.Add(-400 * s), End: host.Add(-360 * s), Result: "done"},
		{Start: host.Add(520 * s), End: host.Add(530 * s), Result: "done"},
		{Start: host.Add(2000 * s), Result: ""},
	}
	for i := range r.Samples {
		if x := &r.Samples[i]; x.Phase == phaseSoak && x.At >= 520*s && x.At <= 530*s {
			x.Latency = ms(700)
		}
	}
	return r
}

// TestRequestsDuringACollectorRunAreAMeasureWithoutAVerdict: requests inside
// a collector run, placed through the host's clock offset, are counted and
// their p95 measured, and the slowest window says how many it held, while
// every gate keeps the verdict it has without the collector observed.
func TestRequestsDuringACollectorRunAreAMeasureWithoutAVerdict(t *testing.T) {
	r := collectorBaseline()
	rep := evaluate(r)
	if len(rep.CollectorRuns) != 1 || rep.CollectorRuns[0].From != 520*s || rep.CollectorRuns[0].To != 530*s {
		t.Fatalf("collector runs in the load = %+v, want the one at 520s-530s", rep.CollectorRuns)
	}
	if rep.SoakCollectorN != 11 || rep.SoakCollectorP95 != ms(700) {
		t.Errorf("collector p95 = %v over %d, want 700ms over 11", rep.SoakCollectorP95, rep.SoakCollectorN)
	}
	w := rep.SlowestWindow
	if w == nil || w.From != 520*s || w.Collector != 10 || w.Overlap != 0 {
		t.Errorf("slowest window = %+v, want 520s with 10 requests during the collector run and none during a cycle", w)
	}

	unobserved := r
	unobserved.CollectorRuns, unobserved.CollectorUnobserved = nil, "needs -ssh to the host as root"
	without := evaluate(unobserved)
	if !slices.Equal(rep.Gates, without.Gates) {
		t.Errorf("gates changed with the collector observed:\n%+v\nwant\n%+v", rep.Gates, without.Gates)
	}
	if !slices.ContainsFunc(without.NotTaken, func(n string) bool {
		return strings.Contains(n, "`flip collect` runs") && strings.Contains(n, "needs -ssh")
	}) {
		t.Errorf("not taken = %q, want the collector runs and why", without.NotTaken)
	}
	if without.SoakCollectorN != 0 || without.SlowestWindow.Collector != 0 {
		t.Errorf("unobserved collector counted %d requests, %d in the slowest window", without.SoakCollectorN, without.SlowestWindow.Collector)
	}
}

// TestACollectorRunStillGoingLastsUntilTheLastObservation: a run with no end
// when read held every request from its start.
func TestACollectorRunStillGoingLastsUntilTheLastObservation(t *testing.T) {
	r := collectorBaseline()
	r.ObservedUntil = 800 * s
	r.CollectorRuns = []collectorRun{{Start: r.LoadStarted.Add(r.HostClockOffset + 690*s)}}
	rep := evaluate(r)
	if len(rep.CollectorRuns) != 1 || !rep.CollectorRuns[0].Running || rep.CollectorRuns[0].To != 800*s {
		t.Fatalf("collector runs = %+v, want one running until 800s", rep.CollectorRuns)
	}
	if rep.SoakCollectorN != 10 {
		t.Errorf("collector requests = %d, want the soak's last 10", rep.SoakCollectorN)
	}
}

func TestWriteReportListsCollectorRunsAndTheirLatency(t *testing.T) {
	r := collectorBaseline()
	r.CollectorRuns = append(r.CollectorRuns, collectorRun{Start: r.LoadStarted.Add(r.HostClockOffset + 600*s), End: r.LoadStarted.Add(r.HostClockOffset + 604*s), Result: "failed"})
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"- `flip collect` ran 2 times in the load window:\n",
		"  - 8m40s into the load (2026-10-31T03:48:40Z) for 10s\n",
		"  - 10m0s into the load (2026-10-31T03:50:00Z) for 4s, failed\n",
		"| p95 latency, soak, during a `flip collect` run | 700.0 ms (16 requests) |",
		"(0 during a scheduler cycle or backup, 10 during a `flip collect` run)",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportSaysCollectorRunsWereNotObserved(t *testing.T) {
	r := collectorBaseline()
	r.CollectorRuns, r.CollectorUnobserved = nil, "the harness started flip web itself, so no flip-collect.timer ran beside it"
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"- `flip collect` runs: not observed: the harness started flip web itself",
		"| p95 latency, soak, during a `flip collect` run | not observed: the harness started flip web itself",
		"(0 during a scheduler cycle or backup; `flip collect` runs not observed)",
		"- `flip collect` runs: the harness started flip web itself",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

// TestRemoteCollectorRunsNeedSSH: without -ssh the journal is out of reach.
func TestRemoteCollectorRunsNeedSSH(t *testing.T) {
	r := &remote{run: func(string) (string, error) { return "", errNeedsSSH }}
	if _, err := r.collectorRuns(); err != errNeedsSSH {
		t.Errorf("collectorRuns = %v, want errNeedsSSH", err)
	}
}
