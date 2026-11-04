package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// unitEntry is one line of `journalctl -o json` that systemd logs about unit.
func unitEntry(at time.Time, unit, messageID string) string {
	return fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","MESSAGE_ID":"%s","UNIT":"%s","_PID":"1","MESSAGE":"systemd says so"}`, at.UnixMicro(), messageID, unit)
}

// TestUnitRestartsBracketEachStopWithTheNextStart: a deploy's
// `systemctl restart` logs Stopping, Stopped, Starting and Started; a crash
// that Restart=on-failure recovers logs the process's exit and the failure
// first. Each unit pairs on its own, a start with no stop before it is no
// restart, and a stop with no start after it is a unit still down when read.
func TestUnitRestartsBracketEachStopWithTheNextStart(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 31, 54, 0, time.UTC)
	const web, scorer = "flip-web.service", "flip-scorer.service"
	journal := strings.Join([]string{
		unitEntry(at.Add(-90*s), web, unitStarted),
		unitEntry(at.Add(-2*s), scorer, "de5b426a63be47a7b6ac3eaac82e2f6f"),
		unitEntry(at.Add(-1*s), scorer, unitSuccess),
		unitEntry(at.Add(-1*s), scorer, unitStopped),
		unitEntry(at.Add(-1*s), scorer, unitStarting),
		unitEntry(at, web, "de5b426a63be47a7b6ac3eaac82e2f6f"),
		unitEntry(at, scorer, unitStarted),
		unitEntry(at.Add(ms(1_400)), web, unitSuccess),
		unitEntry(at.Add(ms(1_400)), web, unitStopped),
		unitEntry(at.Add(ms(1_410)), web, unitStarting),
		unitEntry(at.Add(ms(1_420)), web, unitStarted),
		unitEntry(at.Add(300*s), web, unitProcessExit),
		unitEntry(at.Add(300*s), web, unitFailureResult),
		unitEntry(at.Add(305*s), web, unitRestartScheduled),
		unitEntry(at.Add(305*s), web, unitStopped),
		unitEntry(at.Add(305*s), web, unitStarted),
		unitEntry(at.Add(400*s), scorer, unitStopping),
		"",
	}, "\n")
	got, err := unitRestartsFrom(journal)
	if err != nil {
		t.Fatal(err)
	}
	want := []unitRestart{
		{Unit: remoteScorerUnit, Down: at.Add(-2 * s), Up: at},
		{Unit: remoteWebUnit, Down: at, Up: at.Add(ms(1_420))},
		{Unit: remoteWebUnit, Down: at.Add(300 * s), Up: at.Add(305 * s), Failed: true},
		{Unit: remoteScorerUnit, Down: at.Add(400 * s)},
	}
	if !slices.EqualFunc(got, want, func(a, b unitRestart) bool {
		return a.Unit == b.Unit && a.Down.Equal(b.Down) && a.Up.Equal(b.Up) && a.Failed == b.Failed
	}) {
		t.Errorf("unitRestartsFrom = %+v, want %+v", got, want)
	}
}

func TestUnitRestartsRefuseAnUnreadableJournal(t *testing.T) {
	if _, err := unitRestartsFrom("-- Boot 1 --\n"); err == nil {
		t.Error("unitRestartsFrom read a line that is not journal JSON")
	}
	if got, err := unitRestartsFrom(""); err != nil || len(got) != 0 {
		t.Errorf("unitRestartsFrom(no entries) = %+v, %v, want none", got, err)
	}
}

// TestRemoteUnitRestartsReadBeforeSSHOpened: a restart can be draining when
// SSH opens, so the journal is read from a stop timeout earlier.
func TestRemoteUnitRestartsReadBeforeSSHOpened(t *testing.T) {
	sshOpened := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var query string
	r := &remote{started: sshOpened.Unix(), run: func(script string) (string, error) {
		query = script
		return unitEntry(sshOpened.Add(-20*s), "flip-web.service", unitStopping) + "\n" +
			unitEntry(sshOpened.Add(5*s), "flip-web.service", unitStarted) + "\n", nil
	}}
	got, err := r.unitRestarts()
	if err != nil || len(got) != 1 || !got[0].Down.Equal(sshOpened.Add(-20*s)) {
		t.Fatalf("unitRestarts = %+v, %v, want the restart that began before SSH opened", got, err)
	}
	if want := restartJournal(sshOpened.Add(-restartLookback).Unix()); query != want {
		t.Errorf("restart journal query = %q, want %q", query, want)
	}
	for _, unit := range []string{"UNIT=flip-web.service", "UNIT=flip-scorer.service"} {
		if !strings.Contains(query, unit) {
			t.Errorf("restart journal query %q does not read %s", query, unit)
		}
	}
	if !strings.Contains(query, "MESSAGE_ID=de5b426a63be47a7b6ac3eaac82e2f6f") {
		t.Errorf("restart journal query does not include systemd's stop-job ID: %q", query)
	}

	r = &remote{run: func(string) (string, error) { return "", errNeedsSSH }}
	if _, err := r.unitRestarts(); err != errNeedsSSH {
		t.Errorf("unitRestarts without SSH = %v, want errNeedsSSH", err)
	}
}

// restartBaseline is the baseline run on a host clock 2 s ahead, with
// flip-web restarted 750 s into the load for 3 s, in resilience, failing the
// requests it overlapped.
func restartBaseline() results {
	r := baseline()
	r.LoadStarted = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	r.HostClockOffset = 2 * s
	host := r.LoadStarted.Add(r.HostClockOffset)
	r.UnitRestarts = []unitRestart{
		// Before the load, so no load request saw it.
		{Unit: remoteScorerUnit, Down: host.Add(-300 * s), Up: host.Add(-299 * s)},
		{Unit: remoteWebUnit, Down: host.Add(750 * s), Up: host.Add(753 * s)},
	}
	return r
}

// TestARestartIsMarkedOnTheLoadsClockWithoutAVerdict: a restart is placed
// through the host's clock offset, and no gate's verdict depends on whether
// it was observed, even for the requests it failed.
func TestARestartIsMarkedOnTheLoadsClockWithoutAVerdict(t *testing.T) {
	r := restartBaseline()
	for at := 750 * s; at <= 753*s; at += s {
		r.Samples = append(r.Samples, sample{At: at, Phase: phaseResilience, Kind: kindQuote, Source: sourceQuoteCache, Status: 502, Latency: ms(5)})
	}
	rep := evaluate(r)
	if len(rep.Restarts) != 1 || rep.Restarts[0].Unit != remoteWebUnit || rep.Restarts[0].From != 750*s || rep.Restarts[0].To != 753*s {
		t.Fatalf("restarts in the load = %+v, want flip-web's from 750s to 753s", rep.Restarts)
	}
	if g := gateForProfile(t, rep.Gates, profileResilience, gateResErrors); g.Verdict != verdictFail {
		t.Errorf("502s during a restart = %s (%s), want FAIL", g.Verdict, g.Observed)
	}

	unobserved := r
	unobserved.UnitRestarts, unobserved.RestartsUnobserved = nil, "needs -ssh to the host as root"
	without := evaluate(unobserved)
	if !slices.Equal(rep.Gates, without.Gates) {
		t.Errorf("gates changed with the restart observed:\n%+v\nwant\n%+v", rep.Gates, without.Gates)
	}
	if !slices.ContainsFunc(without.NotTaken, func(n string) bool {
		return strings.Contains(n, "restarts") && strings.Contains(n, "needs -ssh")
	}) {
		t.Errorf("not taken = %q, want the restarts and why", without.NotTaken)
	}
}

func TestAUnitStillDownLastsUntilTheLastObservation(t *testing.T) {
	r := restartBaseline()
	r.ObservedUntil = 810 * s
	r.UnitRestarts = []unitRestart{{Unit: remoteScorerUnit, Down: r.LoadStarted.Add(r.HostClockOffset + 790*s)}}
	rep := evaluate(r)
	if len(rep.Restarts) != 1 || !rep.Restarts[0].Down || rep.Restarts[0].To != 810*s {
		t.Errorf("restarts = %+v, want flip-scorer down until 810s", rep.Restarts)
	}
}

func TestWriteReportMarksEachRestart(t *testing.T) {
	r := restartBaseline()
	host := r.LoadStarted.Add(r.HostClockOffset)
	r.UnitRestarts = append(r.UnitRestarts,
		unitRestart{Unit: remoteScorerUnit, Down: host.Add(760 * s), Up: host.Add(ms(765_500)), Failed: true},
		unitRestart{Unit: remoteWebUnit, Down: host.Add(790 * s)})
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"- `flip-web` and `flip-scorer` restarted 3 times in the load window:\n",
		"  - flip-web down 12m30s into the load (2026-11-01T00:12:30Z) for 3s\n",
		"  - flip-scorer down 12m40s into the load (2026-11-01T00:12:40Z) for 5.5s, after failing\n",
		"  - flip-web down 13m10s into the load (2026-11-01T00:13:10Z), still down when read\n",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportSaysRestartsWereNotObserved(t *testing.T) {
	r := restartBaseline()
	r.UnitRestarts, r.RestartsUnobserved = nil, "the harness started flip web and flip scorer itself"
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	if want := "- `flip-web` and `flip-scorer` restarts: not observed: the harness started flip web and flip scorer itself\n"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}

	r = restartBaseline()
	r.UnitRestarts = r.UnitRestarts[:1]
	got.Reset()
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	if want := "- Neither `flip-web` nor `flip-scorer` restarted in the load window\n"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}

func TestLocalTargetHasNoUnitRestarts(t *testing.T) {
	got, err := (&deployment{}).unitRestarts()
	if err != nil || len(got) != 0 {
		t.Errorf("local unit restarts = %+v, %v; want none", got, err)
	}
}

func TestWriteReportMarksEachMissedMemorySample(t *testing.T) {
	r := restartBaseline()
	r.RSSMissed = []missedSample{
		{At: -ms(1_500), Step: setupSignIn, Reason: "flip-scorer has no main process: restarting (activating, 0 job(s) queued)"},
		{At: ms(751_200), Reason: "flip-web has no main process: restarting (inactive, 1 job(s) queued)"},
	}
	rep := evaluate(r)
	if g := gateForProfile(t, rep.Gates, profileResilience, gateResMemory); g.Verdict != verdictPass {
		t.Errorf("memory gate with a missed sample = %s (%s), want PASS", g.Verdict, g.Observed)
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: rep})
	for _, want := range []string{
		"- 1.5s before load, " + setupSignIn + ": flip-scorer has no main process: restarting (activating, 0 job(s) queued)\n",
		"- 12m31s into the load: flip-web has no main process: restarting (inactive, 1 job(s) queued)\n",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}
