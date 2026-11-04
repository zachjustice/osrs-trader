package main

// restart.go reads flip-web's and flip-scorer's stops and starts from the
// host's systemd journal. Every green merge deploys, so a deploy can restart
// either unit in any run, and the requests it overlaps fail for a reason the
// load did not cause. The report marks each restart as it marks collector
// runs, and only as a diagnostic: a deploy should fail nothing, so no gate
// excuses or excludes a request a restart overlapped.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// systemd's catalog ids for the rest of a long-running unit's life: its stop
// job beginning and ending, its main process exiting, its deactivation in
// success or failure, and an automatic restart being scheduled. Any of them
// means the unit has gone, or is going, down; only unitStarted brings it back.
const (
	unitStopping         = "de5b426a63be47a7b6ac3eaac82e2f6f"
	unitStopped          = "9d1aaa27d60140bd96365438aad20286"
	unitProcessExit      = "98e322203f7a4ed290d09fe03c09fe15"
	unitSuccess          = "7ad2d189f7e94e70a38c781354912448"
	unitFailureResult    = "d9b373ed55a64feb8242e02dbe79a49c"
	unitRestartScheduled = "5eb03494b6584870a536b337290809b3"
	// restartLookback reaches back past flip-web's TimeoutStopSec and
	// RestartSec (deploy/systemd), so a restart already draining when SSH
	// opened keeps its stop.
	restartLookback = 2 * time.Minute
)

// unitRestart is one stretch from a unit's first sign of going down to its
// next start, on the host's clock. Up is zero for a unit still down when the
// journal was read; Failed says systemd recorded a failure on the way down,
// as for a crash rather than a deploy.
type unitRestart struct {
	Unit     string
	Down, Up time.Time
	Failed   bool
}

// restartJournal asks for only systemd's own lines about the two units, so
// neither unit's log crosses the connection.
func restartJournal(since int64) string {
	q := fmt.Sprintf("journalctl -q -o json --no-pager --since @%d UNIT=%s.service UNIT=%s.service", since, remoteWebUnit, remoteScorerUnit)
	for _, id := range []string{unitStopping, unitStopped, unitProcessExit, unitSuccess, unitFailureResult, unitRestartScheduled, unitFailed, unitStarting, unitStarted} {
		q += " MESSAGE_ID=" + id
	}
	return q
}

// unitRestartsFrom pairs each unit's first down line with its next start, in
// journal order. A start with nothing open is the end of a restart that began
// before the journal was read from, or the unit's first start.
func unitRestartsFrom(journal string) ([]unitRestart, error) {
	var out []unitRestart
	open := map[string]int{}
	for _, line := range strings.Split(journal, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e struct {
			Realtime  string `json:"__REALTIME_TIMESTAMP"`
			MessageID string `json:"MESSAGE_ID"`
			Unit      string `json:"UNIT"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("read %s's and %s's journal: %w", remoteWebUnit, remoteScorerUnit, err)
		}
		micros, err := strconv.ParseInt(e.Realtime, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read %s's journal timestamp %q: %w", e.Unit, e.Realtime, err)
		}
		at, unit := time.UnixMicro(micros).UTC(), strings.TrimSuffix(e.Unit, ".service")
		i, down := open[unit]
		switch e.MessageID {
		case unitStarted:
			if down {
				out[i].Up = at
				delete(open, unit)
			}
			continue
		case unitStarting:
			// A start job alone, as at boot, is no restart; after a stop it
			// is the restart still under way.
			continue
		}
		if !down {
			out = append(out, unitRestart{Unit: unit, Down: at})
			i = len(out) - 1
			open[unit] = i
		}
		if e.MessageID == unitFailureResult || e.MessageID == unitFailed {
			out[i].Failed = true
		}
	}
	return out, nil
}

// restartSpan is a restart placed on the load's clock.
type restartSpan struct {
	interval
	Unit   string
	Wall   time.Time // the harness's UTC wall clock at From
	Failed bool
	Down   bool // To is then the last observation, not the unit's start
}

// restartSpans places each restart through the host's clock offset and keeps
// those that overlap the load, from its start to its last observation.
func restartSpans(r results, observedUntil time.Duration) []restartSpan {
	var out []restartSpan
	for _, u := range r.UnitRestarts {
		from := onLoadClock(r, u.Down)
		sp := restartSpan{interval: interval{From: from, To: observedUntil}, Unit: u.Unit, Wall: r.LoadStarted.Add(from).UTC(), Failed: u.Failed, Down: u.Up.IsZero()}
		if !sp.Down {
			sp.To = onLoadClock(r, u.Up)
		}
		if sp.To >= 0 && sp.From <= observedUntil {
			out = append(out, sp)
		}
	}
	return out
}

// onLoadClock is a host-clock instant as a time from load start.
func onLoadClock(r results, host time.Time) time.Duration {
	return host.Add(-r.HostClockOffset).Sub(r.LoadStarted)
}
