package main

// collect.go reads the host's `flip collect` runs from its systemd journal.
// flip-collect.timer starts one a minute after each 5-minute window closes,
// at normal priority, and it writes the market.db each scheduler cycle reads,
// so a slow soak moment may have held one. The report marks them as it marks
// cycles and the backup, but only as a diagnostic: every endpoint gate
// already counts every request, and nothing a collector run overlaps is
// excused or excluded.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// systemd's catalog ids for a unit's start job beginning, and ending in
// success or failure. A oneshot unit's start job lasts until its process
// exits, so the pair brackets one `flip collect` run.
const (
	unitStarting = "7d4958e842da4a758f6c1cdc7b36dcc5"
	unitStarted  = "39f53479d3a045ac8e11786248231fbf"
	unitFailed   = "be02cf6855d2428ba40df7e9d022f03d"
	// collectorTimeout matches TimeoutStartSec in deploy/systemd/flip-collect.service.
	collectorTimeout = 4 * time.Minute
)

// collectorRun is one `flip collect` run on the host's clock. End is zero
// for a run still going when the journal was read; Result is systemd's job
// result, "done" for success.
type collectorRun struct {
	Start, End time.Time
	Result     string
}

// collectorJournal asks for only the collector unit's start-job lines, so
// the collector's own log never crosses the connection.
func collectorJournal(since int64) string {
	return fmt.Sprintf("journalctl -q -o json --no-pager --since @%d UNIT=%s MESSAGE_ID=%s MESSAGE_ID=%s MESSAGE_ID=%s",
		since, remoteCollectUnit, unitStarting, unitStarted, unitFailed)
}

// collectorRunsFrom pairs each start job's beginning with its end, in
// journal order. An end with no beginning belongs to a run that started
// before the journal was read from.
func collectorRunsFrom(journal string) ([]collectorRun, error) {
	var runs []collectorRun
	open := -1
	for _, line := range strings.Split(journal, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e struct {
			Realtime  string `json:"__REALTIME_TIMESTAMP"`
			MessageID string `json:"MESSAGE_ID"`
			JobResult string `json:"JOB_RESULT"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("read %s's journal: %w", remoteCollectUnit, err)
		}
		micros, err := strconv.ParseInt(e.Realtime, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read %s's journal timestamp %q: %w", remoteCollectUnit, e.Realtime, err)
		}
		at := time.UnixMicro(micros).UTC()
		switch e.MessageID {
		case unitStarting:
			runs = append(runs, collectorRun{Start: at})
			open = len(runs) - 1
		case unitStarted, unitFailed:
			if open < 0 {
				continue
			}
			runs[open].End, runs[open].Result = at, e.JobResult
			open = -1
		}
	}
	return runs, nil
}

// collectorSpan is a collector run placed on the load's clock.
type collectorSpan struct {
	interval
	Wall    time.Time // the harness's UTC wall clock at From
	Result  string
	Running bool // To is then the last observation, not the run's end
}

// collectorSpans places each run through the host's clock offset and keeps
// those that overlap the load, from its start to its last observation.
func collectorSpans(r results, observedUntil time.Duration) []collectorSpan {
	var out []collectorSpan
	for _, c := range r.CollectorRuns {
		from := c.Start.Add(-r.HostClockOffset).Sub(r.LoadStarted)
		sp := collectorSpan{interval: interval{From: from, To: observedUntil}, Wall: r.LoadStarted.Add(from).UTC(), Result: c.Result, Running: c.End.IsZero()}
		if !sp.Running {
			sp.To = c.End.Add(-r.HostClockOffset).Sub(r.LoadStarted)
		}
		if sp.To >= 0 && sp.From <= observedUntil {
			out = append(out, sp)
		}
	}
	return out
}
