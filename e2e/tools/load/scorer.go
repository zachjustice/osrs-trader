package main

// scorer.go reads the scorer's cycles from its own log. The market cycle
// runs in `flip scorer` (ADR 0021), so flip web's log no longer holds its
// `market pass` lines: on the host they are in the scorer unit's journal, and
// locally in the scorer's output, which the QA launcher interleaves with flip
// web's. Each line is logged as its cycle ends and names how long the cycle
// took, so it places the cycle without an administrator sign-in.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// scorerPassPrefix starts every cycle line the scorer logs (cmd/flip's
// marketScorer under flip scorer's log prefix).
const scorerPassPrefix = "flip scorer: market pass "

// scorerCycle is one cycle from its `market pass` line, on the host's clock.
// Line is the line as logged, its log timestamp included.
type scorerCycle struct {
	From, To time.Time
	Line     string
}

// scorerJournal asks for the scorer unit's lines since the host's clock read
// since; only its cycle lines are kept.
func scorerJournal(since int64) string {
	return fmt.Sprintf("journalctl -q -o json --no-pager --since @%d -u %s", since, remoteScorerUnit)
}

// scorerCyclesFromJournal reads `journalctl -o json` for the scorer unit.
// The journal's own timestamp is when the line was written, which is the
// cycle's end to the microsecond.
func scorerCyclesFromJournal(journal string) ([]scorerCycle, error) {
	var out []scorerCycle
	for _, line := range strings.Split(journal, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e struct {
			Realtime string `json:"__REALTIME_TIMESTAMP"`
			Message  string `json:"MESSAGE"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("read %s's journal: %w", remoteScorerUnit, err)
		}
		took, ok := passTook(e.Message)
		if !ok {
			continue
		}
		micros, err := strconv.ParseInt(e.Realtime, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read %s's journal timestamp %q: %w", remoteScorerUnit, e.Realtime, err)
		}
		end := time.UnixMicro(micros).UTC()
		out = append(out, scorerCycle{From: end.Add(-took), To: end, Line: e.Message})
	}
	return out, nil
}

// scorerCyclesFromOutput reads the scorer's cycle lines from the QA
// launcher's interleaved output. Their only timestamp is the log package's,
// to the second in loc, so each cycle is widened by the second the
// truncation may have lost.
func scorerCyclesFromOutput(log string, loc *time.Location) []scorerCycle {
	var out []scorerCycle
	for _, line := range strings.Split(log, "\n") {
		before, _, ok := strings.Cut(line, scorerPassPrefix)
		if !ok {
			continue
		}
		took, ok := passTook(line)
		if !ok {
			continue
		}
		stamp := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(before), "[server]"))
		at, err := time.ParseInLocation("2006/01/02 15:04:05", stamp, loc)
		if err != nil {
			continue
		}
		out = append(out, scorerCycle{From: at.Add(-took), To: at.Add(time.Second), Line: line})
	}
	return out
}

// passTook is how long a `market pass <outcome> in <duration>: ...` line's
// cycle took.
func passTook(line string) (time.Duration, bool) {
	_, rest, ok := strings.Cut(line, scorerPassPrefix)
	if !ok {
		return 0, false
	}
	f := strings.Fields(rest)
	if len(f) < 3 || f[1] != "in" {
		return 0, false
	}
	took, err := time.ParseDuration(strings.TrimSuffix(f[2], ":"))
	return took, err == nil && took >= 0
}

// scorerIntervals places each cycle on the load's clock through the host's
// clock offset.
func scorerIntervals(r results) []interval {
	out := make([]interval, len(r.ScorerCycles))
	for i, c := range r.ScorerCycles {
		out[i] = interval{From: c.From.Add(-r.HostClockOffset).Sub(r.LoadStarted), To: c.To.Add(-r.HostClockOffset).Sub(r.LoadStarted)}
	}
	return out
}
