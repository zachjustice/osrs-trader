package main

// CPU counters are cumulative. Each report row uses differences between
// adjacent samples, so a failed read or a restarted unit only loses that
// interval. The counters never participate in release gates.

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

type cpuCounter struct {
	Usec     int64
	Identity string // systemd invocation, so a restart cannot connect counters
	Valid    bool
}

type hostCPU struct {
	User, System, Idle, IOWait, Steal, Other uint64
	Valid                                    bool
}

type cpuSample struct {
	Web, Scorer, Harness cpuCounter
	Host                 hostCPU
	HostSeconds          float64 // host uptime when the counters were read; valid when > 0
}

func parseCPUSample(raw string) *cpuSample {
	c := &cpuSample{}
	section := ""
	for _, line := range strings.Split(raw, "\n") {
		if header, ok := strings.CutPrefix(line, "== cpu "); ok {
			section = header
			continue
		}
		switch {
		case strings.HasPrefix(section, "flip-web "), strings.HasPrefix(section, "flip-scorer "):
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "usage_usec" {
				if n, err := strconv.ParseInt(fields[1], 10, 64); err == nil && n >= 0 {
					counter := &c.Web
					if strings.HasPrefix(section, "flip-scorer ") {
						counter = &c.Scorer
					}
					*counter = cpuCounter{Usec: n, Identity: strings.Fields(section)[1], Valid: true}
				}
			}
		case section == "uptime":
			if f := strings.Fields(line); len(f) > 0 {
				if n, err := strconv.ParseFloat(f[0], 64); err == nil && n > 0 {
					c.HostSeconds = n
				}
			}
		case section == "host":
			f := strings.Fields(line)
			if len(f) < 9 || f[0] != "cpu" {
				continue
			}
			var n [10]uint64
			valid := true
			for i := 0; i < 10 && i+1 < len(f); i++ {
				var err error
				n[i], err = strconv.ParseUint(f[i+1], 10, 64)
				if err != nil {
					valid = false
				}
			}
			if valid {
				c.Host = hostCPU{User: n[0] + n[1], System: n[2], Idle: n[3], IOWait: n[4], Steal: n[7], Other: n[5] + n[6] + n[8] + n[9], Valid: true}
			}
		}
	}
	if !c.Web.Valid && !c.Scorer.Valid && !c.Host.Valid {
		return nil
	}
	return c
}

type cpuAggregate struct {
	total, weighted, peak float64
	n                     int
}

func (a *cpuAggregate) add(share, seconds float64) {
	a.weighted += share * seconds
	a.total += seconds
	a.peak = math.Max(a.peak, share)
	a.n++
}

func (a cpuAggregate) mean() float64 {
	if a.total == 0 {
		return 0
	}
	return a.weighted / a.total
}

func cpuDiff(a, b cpuCounter, seconds float64, identity bool) (float64, bool) {
	if !a.Valid || !b.Valid || seconds <= 0 || b.Usec < a.Usec || identity && (a.Identity == "" || a.Identity != b.Identity) {
		return 0, false
	}
	return float64(b.Usec-a.Usec) / 1e6 / seconds * 100, true
}

func hostDiff(a, b hostCPU) (idle, wait, steal float64, ok bool) {
	if !a.Valid || !b.Valid || b.User < a.User || b.System < a.System || b.Idle < a.Idle || b.IOWait < a.IOWait || b.Steal < a.Steal || b.Other < a.Other {
		return
	}
	total := (b.User - a.User) + (b.System - a.System) + (b.Idle - a.Idle) + (b.IOWait - a.IOWait) + (b.Steal - a.Steal) + (b.Other - a.Other)
	if total == 0 {
		return
	}
	return float64(b.Idle-a.Idle) / float64(total) * 100, float64(b.IOWait-a.IOWait) / float64(total) * 100, float64(b.Steal-a.Steal) / float64(total) * 100, true
}

func writeCPUReport(w io.Writer, r results) {
	measured := false
	for _, m := range r.RSS {
		measured = measured || m.CPU != nil
	}
	if !measured {
		fmt.Fprint(w, "CPU: not measured: needs -ssh to the host\n\n")
		return
	}
	fmt.Fprint(w, "CPU share of one vCPU (mean over valid sample intervals, peak interval; host rows are percentages of host CPU time):\n\n| Window | Source | Mean | Peak | Intervals |\n|---|---|---:|---:|---:|\n")
	for _, window := range cpuWindows(r) {
		var agg [6]cpuAggregate
		for i := 1; i < len(r.RSS); i++ {
			a, b := r.RSS[i-1], r.RSS[i]
			if a.CPU == nil || b.CPU == nil || a.Step != "" || b.Step != "" {
				continue
			}
			from := max(a.At, window.span.From)
			to := min(b.At, window.span.To)
			if to <= from || b.At <= a.At {
				continue
			}
			seconds := (b.At - a.At).Seconds()
			weight := (to - from).Seconds()
			// Cgroup counters are timestamped on the host: the SSH round
			// trip and script startup make harness-side times too noisy.
			hostSeconds := b.CPU.HostSeconds - a.CPU.HostSeconds
			for j, pair := range [3][2]cpuCounter{{a.CPU.Web, b.CPU.Web}, {a.CPU.Scorer, b.CPU.Scorer}, {a.CPU.Harness, b.CPU.Harness}} {
				denominator := hostSeconds
				if j == 2 {
					denominator = seconds
				} else if a.CPU.HostSeconds <= 0 || b.CPU.HostSeconds <= 0 {
					continue
				}
				if share, ok := cpuDiff(pair[0], pair[1], denominator, j < 2); ok {
					agg[j].add(share, weight)
				}
			}
			if idle, wait, steal, ok := hostDiff(a.CPU.Host, b.CPU.Host); ok {
				agg[3].add(idle, weight)
				agg[4].add(wait, weight)
				agg[5].add(steal, weight)
			}
		}
		for i, name := range []string{"flip web", "flip scorer", "harness", "host idle", "host iowait", "host steal"} {
			a := agg[i]
			if a.n == 0 {
				fmt.Fprintf(w, "| %s | %s | - | - | 0 |\n", window.name, name)
			} else {
				fmt.Fprintf(w, "| %s | %s | %.1f%% | %.1f%% | %d |\n", window.name, name, a.mean(), a.peak, a.n)
			}
		}
	}
	fmt.Fprint(w, "\n")
}

type cpuWindow struct {
	name string
	span interval
}

func cpuWindows(r results) []cpuWindow {
	var out []cpuWindow
	for _, ph := range phaseOrder {
		if span, ok := r.Phases[ph]; ok {
			out = append(out, cpuWindow{string(ph), span})
		}
	}
	for i, c := range r.ScorerCycles {
		from := c.From.Sub(r.LoadStarted.Add(r.HostClockOffset))
		to := c.To.Sub(r.LoadStarted.Add(r.HostClockOffset))
		if to > from {
			out = append(out, cpuWindow{fmt.Sprintf("scheduler cycle %d", i+1), interval{from, to}})
		}
	}
	return out
}
