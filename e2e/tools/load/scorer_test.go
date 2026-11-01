package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scorerEntry is one line of `journalctl -o json` for the scorer unit.
func scorerEntry(at time.Time, message string) string {
	return fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","_SYSTEMD_UNIT":"flip-scorer.service","MESSAGE":%q}`, at.UnixMicro(), message)
}

func sameCycles(a, b []scorerCycle) bool {
	return slices.EqualFunc(a, b, func(x, y scorerCycle) bool {
		return x.From.Equal(y.From) && x.To.Equal(y.To) && x.Line == y.Line
	})
}

// TestHostScorerCyclesEndWhenTheirLineWasWritten: on the host, a cycle ends
// at its line's journal timestamp and began the logged duration earlier; the
// scorer's other lines are not cycles.
func TestHostScorerCyclesEndWhenTheirLineWasWritten(t *testing.T) {
	at := time.Date(2026, 11, 1, 14, 0, 10, 489_000_000, time.UTC)
	pass := "2026/11/01 14:00:10 flip scorer: market pass scored in 10.489s: bulk fetch 22ms, score 480m 2.216s"
	failed := "2026/11/01 14:05:01 flip scorer: market pass failed in 1s: bulk fetch 1s"
	journal := strings.Join([]string{
		scorerEntry(at.Add(-11*s), "Started flip-scorer.service - flip market scorer."),
		scorerEntry(at, pass),
		scorerEntry(at.Add(ms(10)), "2026/11/01 14:00:10 flip scorer: published generation 7: scored"),
		scorerEntry(at.Add(291*s), failed),
		"",
	}, "\n")
	got, err := scorerCyclesFromJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	want := []scorerCycle{
		{From: at.Add(-ms(10_489)), To: at, Line: pass},
		{From: at.Add(290 * s), To: at.Add(291 * s), Line: failed},
	}
	if !sameCycles(got, want) {
		t.Errorf("scorerCyclesFromJournal = %+v, want %+v", got, want)
	}
	if _, err := scorerCyclesFromJournal("-- Boot 1 --\n"); err == nil {
		t.Error("scorerCyclesFromJournal read a line that is not journal JSON")
	}
}

// TestRemoteScorerCyclesReadTheScorersUnit: on the host the cycles come from
// the scorer's unit, not flip web's, from when SSH opened.
func TestRemoteScorerCyclesReadTheScorersUnit(t *testing.T) {
	sshOpened := time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)
	var query string
	r := &remote{started: sshOpened.Unix(), run: func(script string) (string, error) {
		query = script
		return scorerEntry(sshOpened.Add(5*s), "2026/11/01 14:00:05 flip scorer: market pass scored in 4s: score 4s"), nil
	}}
	got, err := r.scorerCycles()
	if err != nil || len(got) != 1 || !got[0].From.Equal(sshOpened.Add(s)) {
		t.Fatalf("scorerCycles = %+v, %v, want one cycle from 14:00:01", got, err)
	}
	for _, want := range []string{"-u " + remoteScorerUnit, fmt.Sprintf("--since @%d", sshOpened.Unix())} {
		if !strings.Contains(query, want) {
			t.Errorf("journal query %q does not contain %q", query, want)
		}
	}
	if strings.Contains(query, remoteWebUnit) {
		t.Errorf("journal query %q reads flip web's unit", query)
	}
}

// TestLocalScorerCyclesComeFromTheScorersOutput: locally the QA launcher
// interleaves flip web's output with the scorer's; only the scorer's cycle
// lines count, each widened by the second its log timestamp truncates.
func TestLocalScorerCyclesComeFromTheScorersOutput(t *testing.T) {
	pass := "[server] 2026/11/01 14:00:10 flip scorer: market pass scored in 2.5s: score 2.5s"
	log := strings.Join([]string{
		"[server] 2026/11/01 14:00:00 flip web: listening",
		pass,
		"[server] 2026/11/01 14:00:10 flip scorer: published generation 1: scored",
		"[server] 2026/11/01 14:00:11 flip web: market pass scored in 9s: not the scorer's",
		"",
	}, "\n")
	path := filepath.Join(t.TempDir(), "server.log")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (&deployment{serverLogPath: path}).scorerCycles()
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 11, 1, 14, 0, 10, 0, time.Local)
	want := []scorerCycle{{From: end.Add(-ms(2500)), To: end.Add(s), Line: pass}}
	if !sameCycles(got, want) {
		t.Errorf("scorerCycles = %+v, want %+v", got, want)
	}
}

func TestLocalScorerCyclesReturnLogReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-server.log")
	if _, err := (&deployment{serverLogPath: path}).scorerCycles(); err == nil {
		t.Fatal("scorerCycles succeeded for a missing server log")
	}
}

// TestScorerCyclesMarkCyclesWithoutAdministratorHealth: with no
// administrator sign-in there are no health completions, and the scorer's
// log alone keeps the growth gate from comparing samples inside cycles. The
// cycles are on the host's clock, which runs 3 s ahead here.
func TestScorerCyclesMarkCyclesWithoutAdministratorHealth(t *testing.T) {
	r := cycleSoak(func(time.Duration) int64 { return 150_000 })
	r.Completions, r.HealthError = nil, errNoAdministrator.Error()
	r.LoadStarted = time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)
	r.HostClockOffset = 3 * s
	host := func(at time.Duration) time.Time { return r.LoadStarted.Add(at + r.HostClockOffset) }
	r.ScorerCycles = []scorerCycle{
		{From: host(95 * s), To: host(105 * s)},
		{From: host(395 * s), To: host(405 * s)},
		{From: host(685 * s), To: host(700 * s)},
	}
	g := gateNamed(t, evaluate(r).Gates, gateMemoryGrowth)
	if want := "+0.0% (146.5 MiB at 2m20s -> 146.5 MiB at 11m20s"; g.Verdict != verdictPass || !strings.HasPrefix(g.Observed, want) {
		t.Errorf("growth with the scorer's cycles = %s (%s), want PASS from %q", g.Verdict, g.Observed, want)
	}

	r.ScorerCycles, r.ScorerLogUnobserved = nil, "needs -ssh to the host as root"
	rep := evaluate(r)
	if g := gateNamed(t, rep.Gates, gateMemoryGrowth); g.Verdict != verdictFail {
		t.Errorf("growth with no cycle marked = %s (%s), want FAIL from the cycles' lift", g.Verdict, g.Observed)
	}
	if notTaken := strings.Join(rep.NotTaken, "\n"); !strings.Contains(notTaken, "scheduler cycles in the scorer's log: needs -ssh") {
		t.Errorf("not taken = %v, want the scorer's log named", rep.NotTaken)
	}
}
