package main

// slow.go reads where the server says its slow requests spent their time.
// flip web logs one line for each request over its 250 ms base budget,
// splitting the total into waiting for a work slot, for a Recommendation
// waiting for a preflight slot, and running (internal/tradelog/web's
// request_timing.go). The client's latency alone cannot tell waiting from
// work, so the report sets these beside each endpoint's gate.

import (
	"strconv"
	"strings"
	"time"
)

// slowRequestPrefix starts every slow-request line flip web logs.
const slowRequestPrefix = "flip web: slow request "

// slowRequest is one slow-request line. Preflight is set only for a
// request that went through the Recommendation preflight bound.
type slowRequest struct {
	Start                time.Time
	Route                string
	Status               int
	Total, WorkWait, Run time.Duration
	PreflightWait        time.Duration
	Preflight            bool
}

// slowRequests are the log's slow-request lines; a line missing a field
// the report needs is skipped rather than guessed at.
func slowRequests(log string) []slowRequest {
	var out []slowRequest
	for _, line := range strings.Split(log, "\n") {
		_, rest, ok := strings.Cut(line, slowRequestPrefix)
		if !ok {
			continue
		}
		var route []string
		fields := map[string]string{}
		for _, tok := range strings.Fields(rest) {
			if k, v, ok := strings.Cut(tok, "="); ok {
				fields[k] = v
			} else {
				route = append(route, tok)
			}
		}
		x := slowRequest{Route: strings.Join(route, " ")}
		var err error
		if x.Start, err = time.Parse(time.RFC3339Nano, fields["start"]); err != nil {
			continue
		}
		if x.Status, err = strconv.Atoi(fields["status"]); err != nil {
			continue
		}
		ok = true
		for name, d := range map[string]*time.Duration{"total": &x.Total, "work_wait": &x.WorkWait, "run": &x.Run} {
			if *d, err = time.ParseDuration(fields[name]); err != nil {
				ok = false
			}
		}
		if v, has := fields["preflight_wait"]; has {
			x.Preflight = true
			if x.PreflightWait, err = time.ParseDuration(v); err != nil {
				ok = false
			}
		}
		if ok {
			out = append(out, x)
		}
	}
	return out
}

// spread is the p50 and p95 of a set of durations.
type spread struct{ P50, P95 time.Duration }

func spreadOf(ds []time.Duration) spread {
	return spread{percentile(ds, 0.5), percentile(ds, 0.95)}
}

// slowSummary is one endpoint's slow soak requests.
type slowSummary struct {
	N                            int
	WorkWait, PreflightWait, Run spread
	Preflight                    bool
}

// summarizeSlow groups the slow requests that arrived in the soak by the
// endpoint whose route they name.
func summarizeSlow(r results) map[string]slowSummary {
	if _, ok := r.Phases[phaseSoak]; !ok {
		return nil
	}
	type times struct{ work, preflight, run []time.Duration }
	grouped := map[string]*times{}
	for _, e := range endpoints {
		grouped[e.Path] = &times{}
	}
	for _, x := range r.SlowRequests {
		// x.Start came from the host's clock. Map it into the harness clock
		// before selecting a phase, since LoadStarted came from the harness.
		if p, ok := phaseAt(x.Start.Add(-r.HostClockOffset).Sub(r.LoadStarted), r.Phases); !ok || p != phaseSoak {
			continue
		}
		for _, e := range endpoints {
			if e.Route != x.Route {
				continue
			}
			t := grouped[e.Path]
			t.work = append(t.work, x.WorkWait)
			t.run = append(t.run, x.Run)
			if x.Preflight {
				t.preflight = append(t.preflight, x.PreflightWait)
			}
		}
	}
	out := map[string]slowSummary{}
	for path, t := range grouped {
		out[path] = slowSummary{
			N: len(t.run), WorkWait: spreadOf(t.work), Run: spreadOf(t.run),
			PreflightWait: spreadOf(t.preflight), Preflight: len(t.preflight) > 0,
		}
	}
	return out
}
