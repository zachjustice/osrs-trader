package main

// report.go renders a run as Markdown the runbook includes verbatim: the
// host, the traffic actually sent, every measure, every gate with its
// verdict, and the measures that could not be taken. Resilience is its own
// section so it is never read as the latency benchmark.

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

func writeReport(w io.Writer, out *runOutput) {
	o, r, rep, host := out.Options, out.Results, out.Report, out.Host
	p := func(format string, args ...any) { fmt.Fprintf(w, format, args...) }
	local := o.RemoteURL == ""

	p("## Load rehearsal %s\n\n", out.Started.Format(time.RFC3339))
	cores := "unknown"
	if host.Cores > 0 {
		cores = strconv.Itoa(host.Cores)
	}
	p("### Server host\n\n| | |\n|---|---|\n")
	p("| OS | %s |\n| CPU | %s |\n| Logical CPUs | %s |\n| Memory | %s |\n| Disk | %s |\n\n", host.OS, host.CPU, cores, host.Memory, host.Disk)

	p("### Run\n\n")
	p("- Deployment: %s\n", out.Deployment)
	addrs := "one loopback source address per Account"
	switch {
	case !local:
		addrs = "every Account from this machine's address"
	case !out.DistinctAddrs:
		addrs = "every Account from 127.0.0.1"
	}
	p("- %d active Test Accounts with Paid access, two Linked devices each, one active; %s; set up through production routes in %s\n", o.Accounts, addrs, out.SetupTook.Round(time.Second))
	p("- Personal preferences, set on every Account before the load: %s\n", loadPreferencesSummary)
	pool := "outside the Market Snapshot"
	if !out.OnDemandPool {
		pool = "in the Market Snapshot (no on-demand item was found)"
	}
	p("- Scheduler interval %ds; Quote pool %d items %s; %d admitted items mark full pipelines\n", o.TickSeconds, out.QuotePool, pool, r.PipelineMarkers)
	s := o.Representative
	p("- Representative: one interaction per Account every %s (%s); %d requests/s sustained; %d-request bursts every %s; %d-item cold Quote burst then refreshes every %s; tax config every %s, evidence every %s on UTC boundaries, idle Recommendations every %s\n",
		s.InteractionEvery, kindsList(interactionMix), s.RatePerSecond, s.BurstSize, s.BurstEvery, s.QuoteItems, s.QuoteTTL, s.TaxConfigEvery, s.EvidenceEvery, s.IdleRecommendEvery)
	p("- Resilience: every Account sends 30 Recommendations every %s (60/min) beside its intended Plugin traffic; Account bursts are staggered\n", o.Abusive.AbusiveRecommendEvery)
	p("- Phases:")
	for _, ph := range phaseOrder {
		if iv, ok := r.Phases[ph]; ok {
			p(" %s %s;", ph, (iv.To - iv.From).Round(time.Second))
		}
	}
	p("\n")
	if r.Backup != nil {
		p("- `flip journal backup` ran %s into the run for %s: %s\n", r.Backup.Start.Round(time.Second), (r.Backup.End - r.Backup.Start).Round(time.Millisecond), orUnknown(firstNonEmpty(r.Backup.Err, r.Backup.Line)))
	}
	writeCollectorRuns(p, r, rep)
	writeRestarts(p, r, rep)
	p("\n")

	p("### Measures\n\n| Measure | Value |\n|---|---|\n")
	p("| p95 latency, soak, during scheduler cycle or backup | %s (%d requests) |\n", msString(rep.SoakOverlapP95), rep.SoakOverlapN)
	if r.Backup != nil && r.Backup.Err == "" {
		p("| p95 latency, soak, during the backup | %s (%d requests) |\n", msString(rep.SoakBackupP95), rep.SoakBackupN)
	}
	collector := fmt.Sprintf("%s (%d requests)", msString(rep.SoakCollectorP95), rep.SoakCollectorN)
	switch {
	case r.CollectorUnobserved != "":
		collector = "not observed: " + r.CollectorUnobserved
	case rep.SoakCollectorN == 0:
		collector = "no soak request fell during one"
	}
	p("| p95 latency, soak, during a `flip collect` run | %s |\n", collector)
	for _, ph := range phaseOrder {
		if _, ok := r.Phases[ph]; ok {
			p("| p95 latency, %s | %s (%d requests) |\n", ph, msString(rep.P95[ph]), rep.Counts[ph])
		}
	}
	p("| Planned Decisions sent as Recommendations, no advice with an item yet | %s |\n", decisionsSent(rep))
	setupPeak := "not measured"
	if rep.SetupPeak.Step != "" {
		setupPeak = fmt.Sprintf("%s%s (%s)", memoryString(rep.SetupPeak), processes(rep.SetupPeak), rep.SetupPeak.Step)
	}
	p("| Peak resident plus swapped memory during setup | %s |\n", setupPeak)
	p("| Peak resident plus swapped memory under load | %s%s |\n", memoryString(rep.LoadPeak), processes(rep.LoadPeak))
	p("| Soak resident plus swapped memory, first -> last | %s at %s -> %s at %s%s |\n", mibString(rep.First.total()), rep.First.At.Round(time.Second), mibString(rep.Last.total()), rep.Last.At.Round(time.Second), residentAlone(rep.First.SwapUnknown || rep.Last.SwapUnknown))
	p("| Soak resident plus swapped memory, compared for growth | %s |\n", growthSamples(rep))
	p("| Scheduler cycles completed | %d; timed durations %s; gaps %s |\n", len(r.Completions), durations(rep.CycleDurations), durations(rep.CompletionGaps))
	scorerCycles := strconv.Itoa(len(r.ScorerCycles))
	if r.ScorerLogUnobserved != "" {
		scorerCycles = "not measured: " + r.ScorerLogUnobserved
	}
	p("| Scheduler cycles in the scorer's log | %s |\n", scorerCycles)
	if local {
		p("| Full market pipelines at the fake Wiki | %d (%d not explained by a scheduler cycle) |\n", rep.PipelineCount, rep.AccountPipelines)
		p("| Fake Wiki requests | %s |\n", counts(r.WikiRequests))
	}
	busy := strconv.Itoa(r.ServerBusyLines)
	if r.ServerLogUnobserved != "" {
		busy = "not measured: " + r.ServerLogUnobserved
	}
	p("| Database-busy lines in the server log | %s |\n", busy)
	integrity := orUnknown(r.Integrity)
	if r.IntegrityUnobserved != "" {
		integrity = "not measured: " + r.IntegrityUnobserved
	}
	p("| Journal integrity after resilience | %s |\n\n", integrity)

	if len(r.ScorerCycles) > 0 {
		p("Scheduler cycle stages from the scorer's log, in order:\n\n```\n")
		for _, c := range r.ScorerCycles {
			p("%s\n", c.Line)
		}
		p("```\n\n")
	}

	p("Resident plus swapped memory over time (MiB), from load start, as the sum = flip web + flip scorer; setup samples come before it:\n\n```\n")
	underLoad := slices.DeleteFunc(slices.Clone(r.RSS), func(m rssSample) bool { return m.Step != "" })
	for _, m := range r.RSS {
		if m.Step != "" {
			p("%7s %s  before load: %s\n", m.At.Round(10*time.Millisecond), sumOfProcesses(m), m.Step)
		}
	}
	for i, m := range underLoad {
		p("%7s %s", m.At.Round(time.Second), sumOfProcesses(m))
		if i%4 == 3 || i == len(underLoad)-1 {
			p("\n")
		} else {
			p("   ")
		}
	}
	p("```\n\n")
	if len(r.RSSMissed) > 0 {
		p("Memory samples missed because a unit was restarting through both reads; the memory gates judged the samples either side:\n\n")
		for _, m := range r.RSSMissed {
			when := fmt.Sprintf("%s into the load", m.At.Round(time.Second))
			if m.Step != "" {
				when = fmt.Sprintf("%s before load, %s", (-m.At).Round(10*time.Millisecond), m.Step)
			}
			p("- %s: %s\n", when, m.Reason)
		}
		p("\n")
	}
	writeCPUReport(w, r)

	p("Latency and status codes by phase and request (0 is no response):\n\n| Phase | Request | Requests | p95 latency | Statuses |\n|---|---|---|---|---|\n")
	for _, ph := range phaseOrder {
		byKind := out.Statuses[ph]
		for _, k := range slices.Sorted(maps.Keys(byKind)) {
			l := rep.ByKind[ph][k]
			p("| %s | %s | %d | %s | %s |\n", ph, k, l.N, msString(l.P95), statusList(byKind[k]))
		}
	}
	p("\n")

	writeUnexpectedStatuses(p, rep)

	writeSlowRequests(p, r, rep)

	if w := rep.SlowestWindow; w != nil {
		collector := fmt.Sprintf(", %d during a `flip collect` run", w.Collector)
		if r.CollectorUnobserved != "" {
			collector = "; `flip collect` runs not observed"
		}
		p("Slowest %s soak window: %s - %s into the load, from %s; p95 %s over %d requests (%d during a scheduler cycle or backup%s); %s\n\n",
			latencyWindow, w.From.Round(time.Second), w.To.Round(time.Second), w.Wall.Format(time.RFC3339), msString(w.P95), w.N, w.Overlap, collector, mixList(w.Mix))
	}

	for _, profile := range []string{profileRepresentative, profileResilience} {
		title := "Representative gates (the latency benchmark)"
		if profile == profileResilience {
			title = "Resilience gates (not a latency benchmark)"
		}
		var rows []gate
		for _, g := range rep.Gates {
			if g.Profile == profile {
				rows = append(rows, g)
			}
		}
		if len(rows) == 0 {
			continue
		}
		p("### %s: %s\n\n| Gate | Threshold | Observed | Verdict |\n|---|---|---|---|\n", title, overall(rows))
		for _, g := range rows {
			p("| %s | %s | %s | %s |\n", g.Name, g.Threshold, g.Observed, g.Verdict)
		}
		p("\n")
	}

	p("### Not measured\n\n")
	if len(rep.NotTaken) == 0 {
		p("Every listed measure was taken.\n")
	}
	for _, n := range rep.NotTaken {
		p("- %s\n", n)
	}
	if local {
		p("\nThe fake Wiki counts a pipeline only when the wiki client's five-minute cache misses, so a tick it answered from cache is a completed cycle with no counted pipeline; that can undercount pipelines but never invents an Account-triggered one.\n")
	} else {
		p("\nLatency includes the network round trip from this machine to the host; run from a machine in the host's region to judge the server.\n")
	}
}

// writeCollectorRuns lists each `flip collect` run that overlapped the load,
// from load start on the harness's clock, as the slowest window is.
func writeCollectorRuns(p func(string, ...any), r results, rep report) {
	switch {
	case r.CollectorUnobserved != "":
		p("- `flip collect` runs: not observed: %s\n", r.CollectorUnobserved)
		return
	case len(rep.CollectorRuns) == 0:
		p("- `flip collect` ran no run in the load window\n")
		return
	}
	p("- `flip collect` ran %d times in the load window:\n", len(rep.CollectorRuns))
	for _, c := range rep.CollectorRuns {
		took := fmt.Sprintf("for %s", (c.To - c.From).Round(time.Millisecond))
		switch {
		case c.Running:
			took = "still running when read"
		case c.Result != "done":
			took += ", " + orUnknown(c.Result)
		}
		p("  - %s into the load (%s) %s\n", c.From.Round(time.Second), c.Wall.Format(time.RFC3339), took)
	}
}

// writeRestarts lists each flip-web and flip-scorer restart that overlapped
// the load, from load start on the harness's clock, as collector runs are.
func writeRestarts(p func(string, ...any), r results, rep report) {
	switch {
	case r.RestartsUnobserved != "":
		p("- `flip-web` and `flip-scorer` restarts: not observed: %s\n", r.RestartsUnobserved)
		return
	case len(rep.Restarts) == 0:
		p("- Neither `flip-web` nor `flip-scorer` restarted in the load window\n")
		return
	}
	p("- `flip-web` and `flip-scorer` restarted %d times in the load window:\n", len(rep.Restarts))
	for _, u := range rep.Restarts {
		took := fmt.Sprintf(" for %s", (u.To - u.From).Round(time.Millisecond))
		if u.Down {
			took = ", still down when read"
		}
		if u.Failed {
			took += ", after failing"
		}
		p("  - %s down %s into the load (%s)%s\n", u.Unit, u.From.Round(time.Second), u.Wall.Format(time.RFC3339), took)
	}
}

// writeUnexpectedStatuses sets out when each request type's unexpected
// statuses came, so a restart's failures read apart from an overload's.
func writeUnexpectedStatuses(p func(string, ...any), rep report) {
	p("Unexpected statuses by request and minute of the load, with the server's error code where the body carried one (0 is no response):\n\n")
	if len(rep.UnexpectedStatuses) == 0 {
		p("No request had an unexpected status.\n\n")
		return
	}
	p("| Request | Minute of the load | Phases | Statuses |\n|---|---|---|---|\n")
	for _, m := range rep.UnexpectedStatuses {
		phases := make([]string, len(m.Phases))
		for i, ph := range m.Phases {
			phases[i] = string(ph)
		}
		var statuses []string
		for _, a := range slices.SortedFunc(maps.Keys(m.Statuses), func(a, b answer) int {
			if a.Status != b.Status {
				return a.Status - b.Status
			}
			return strings.Compare(a.Code, b.Code)
		}) {
			s := strconv.Itoa(a.Status)
			if a.Code != "" {
				s += " " + a.Code
			}
			statuses = append(statuses, fmt.Sprintf("%s x%d", s, m.Statuses[a]))
		}
		p("| %s | %dm | %s | %s |\n", m.Kind, m.Minute, strings.Join(phases, ", "), strings.Join(statuses, ", "))
	}
	p("\n")
}

// writeSlowRequests sets out, for each gated endpoint in soak and recovery,
// how the server says its slow requests divided their time between waiting
// for a slot and running.
func writeSlowRequests(p func(string, ...any), r results, rep report) {
	p("Slow requests by endpoint, from the server's log of each request over 250 ms (p50 / p95; waiting for a work slot, for a Recommendation's preflight slot, and running):\n\n")
	if r.ServerLogUnobserved != "" {
		p("Not measured: %s\n\n", r.ServerLogUnobserved)
		return
	}
	if r.SlowRequestsUnobserved != "" {
		p("Not measured: %s\n\n", r.SlowRequestsUnobserved)
		return
	}
	if len(rep.Slow) == 0 {
		p("Not measured: this run had no soak or recovery phase.\n\n")
		return
	}
	p("| Phase | Endpoint | Slow requests | Work-slot wait | Preflight wait | Running |\n|---|---|---|---|---|---|\n")
	for _, lp := range latencyPhases {
		byPath, ok := rep.Slow[lp.Phase]
		if !ok {
			continue
		}
		for _, e := range endpoints {
			s := byPath[e.Path]
			if s.N == 0 {
				p("| %s | %s | 0 | - | - | - |\n", lp.Phase, e.Path)
				continue
			}
			preflight := "-"
			if s.Preflight {
				preflight = spreadString(s.PreflightWait)
			}
			p("| %s | %s | %d | %s | %s | %s |\n", lp.Phase, e.Path, s.N, spreadString(s.WorkWait), preflight, spreadString(s.Run))
		}
	}
	p("\n")
}

// processes names each process's share of a sample's sum.
func processes(m rssSample) string {
	return fmt.Sprintf("; flip web %s, flip scorer %s", mibString(m.Web.total()), mibString(m.Scorer.total()))
}

// sumOfProcesses is one memory sample's sum and its two parts, in MiB.
func sumOfProcesses(m rssSample) string {
	mib := func(kib int64) float64 { return float64(kib) / 1024 }
	return fmt.Sprintf("%6.1f = %5.1f + %5.1f", mib(m.total()), mib(m.Web.total()), mib(m.Scorer.total()))
}

func spreadString(s spread) string { return msString(s.P50) + " / " + msString(s.P95) }

// overall is a profile's verdict: FAIL if any gate failed, PASS only if
// every gate was measured and passed.
func overall(gates []gate) verdict {
	v := verdictPass
	for _, g := range gates {
		switch g.Verdict {
		case verdictFail:
			return verdictFail
		case verdictNotMeasured:
			v = verdictNotMeasured
		}
	}
	return v
}

func kindsList(ks []kind) string {
	s := make([]string, len(ks))
	for i, k := range ks {
		s[i] = string(k)
	}
	return strings.Join(s, ", ")
}

func statusList(m map[int]int) string {
	var s []string
	for _, code := range slices.Sorted(maps.Keys(m)) {
		s = append(s, fmt.Sprintf("%d x%d", code, m[code]))
	}
	return strings.Join(s, ", ")
}

func mixList(m map[kind]int) string {
	var s []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		s = append(s, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(s, ", ")
}

func counts(m map[string]int) string {
	var s []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		s = append(s, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(s, ", ")
}

// growthSamples names the samples the growth gate compared, which are
// the first and last outside a scheduler cycle or the backup.
func growthSamples(rep report) string {
	if !rep.GrowthMeasured {
		return "not measured: " + rep.GrowthUnmeasured
	}
	return fmt.Sprintf("%s at %s -> %s at %s (%+.1f%%)%s", mibString(rep.GrowthFrom.total()), rep.GrowthFrom.At.Round(time.Second), mibString(rep.GrowthTo.total()), rep.GrowthTo.At.Round(time.Second), rep.Growth*100, residentAlone(rep.GrowthFrom.SwapUnknown || rep.GrowthTo.SwapUnknown))
}

// decisionsSent says, phase by phase, how many planned Decisions went out
// as Recommendations: those are timed on the Recommendation endpoint, so
// the Decision endpoint's gate saw fewer requests than were planned.
func decisionsSent(rep report) string {
	var s []string
	for _, ph := range phaseOrder {
		if n := rep.DecisionsPlanned[ph]; n > 0 {
			s = append(s, fmt.Sprintf("%s %d of %d", ph, rep.DecisionsAsRecommendations[ph], n))
		}
	}
	if len(s) == 0 {
		return "no Decisions planned"
	}
	return strings.Join(s, "; ")
}

func durations(ds []time.Duration) string {
	if len(ds) == 0 {
		return "none"
	}
	s := make([]string, len(ds))
	for i, d := range ds {
		s[i] = d.Round(100 * time.Millisecond).String()
	}
	return strings.Join(s, " ")
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
