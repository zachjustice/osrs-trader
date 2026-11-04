package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

const cpuFixture = "== cpu flip-web invocation-a\nusage_usec 12000000\n== cpu flip-scorer invocation-b\nusage_usec 4000000\n== cpu harness\n101 (load worker) R 1 1 1 0 0 0 0 0 0 0 150 50 0 0\n== cpu clock\n100\n== cpu host\ncpu  100 20 30 400 10 0 0 5 0 0\n"

func TestParseCPUSampleFromRemoteFixture(t *testing.T) {
	got := parseCPUSample(cpuFixture)
	if got == nil || !got.Web.Valid || got.Web.Usec != 12000000 || got.Web.Identity != "invocation-a" || !got.Scorer.Valid || got.Scorer.Usec != 4000000 || !got.Harness.Valid || got.Harness.Usec != 2000000 || !got.Host.Valid || got.Host.User != 120 || got.Host.System != 30 || got.Host.Idle != 400 || got.Host.IOWait != 10 || got.Host.Steal != 5 {
		t.Fatalf("CPU fixture parsed as %+v", got)
	}
}

func TestCPUReportSkipsRestartAndReadGaps(t *testing.T) {
	r := results{Phases: map[phase]interval{phaseSoak: {0, 30 * time.Second}}}
	r.RSS = []rssSample{
		{At: 0, CPU: &cpuSample{Web: cpuCounter{Usec: 0, Identity: "a", Valid: true}, Scorer: cpuCounter{Valid: true, Identity: "s"}, Harness: cpuCounter{Valid: true}, Host: hostCPU{Valid: true}}},
		{At: 10 * time.Second, CPU: &cpuSample{Web: cpuCounter{Usec: 5e6, Identity: "a", Valid: true}, Scorer: cpuCounter{Usec: 2e6, Identity: "s", Valid: true}, Harness: cpuCounter{Usec: 1e6, Valid: true}, Host: hostCPU{User: 50, System: 20, Idle: 20, IOWait: 5, Steal: 5, Valid: true}}},
		{At: 20 * time.Second, CPU: &cpuSample{Web: cpuCounter{Usec: 1e6, Identity: "b", Valid: true}, Scorer: cpuCounter{Usec: 4e6, Identity: "s", Valid: true}, Harness: cpuCounter{Usec: 2e6, Valid: true}, Host: hostCPU{User: 100, System: 40, Idle: 40, IOWait: 10, Steal: 10, Valid: true}}},
		{At: 30 * time.Second, CPU: nil},
	}
	var b bytes.Buffer
	writeCPUReport(&b, r)
	got := b.String()
	for _, want := range []string{"| soak | flip web | 50.0% | 50.0% | 1 |", "| soak | flip scorer | 20.0% | 20.0% | 2 |", "| soak | harness | 10.0% | 10.0% | 2 |", "| soak | host idle | 20.0% | 20.0% | 2 |"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestRemoteMemoryKeepsCPUReadOptional(t *testing.T) {
	var script string
	r := &remote{run: func(s string) (string, error) {
		script = s
		return "== flip-web\nVmRSS: 100 kB\nVmSwap: 0 kB\n== flip-scorer\nVmRSS: 200 kB\nVmSwap: 0 kB\n" + cpuFixture, nil
	}}
	m, err := r.memory()
	if err != nil || m.KiB != 300 || m.CPU == nil || !m.CPU.Host.Valid {
		t.Fatalf("remote memory and CPU = %+v, %v", m, err)
	}
	for _, want := range []string{"/sys/fs/cgroup$group/cpu.stat", "/proc/stat", "/proc/", "CLK_TCK"} {
		if !strings.Contains(script, want) {
			t.Errorf("one-round-trip script lacks %q", want)
		}
	}
	r.run = func(string) (string, error) {
		return "== flip-web\nVmRSS: 100 kB\nVmSwap: 0 kB\n== flip-scorer\nVmRSS: 200 kB\nVmSwap: 0 kB\n", nil
	}
	m, err = r.memory()
	if err != nil || m.KiB != 300 || m.CPU != nil {
		t.Fatalf("failed CPU read changed memory: %+v, %v", m, err)
	}
}

func TestCPUReportIncludesSchedulerCycleWindow(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	r := results{LoadStarted: start, ScorerCycles: []scorerCycle{{From: start.Add(5 * time.Second), To: start.Add(15 * time.Second)}}}
	r.RSS = []rssSample{
		{At: 0, CPU: &cpuSample{Web: cpuCounter{Valid: true, Identity: "a"}}},
		{At: 10 * time.Second, CPU: &cpuSample{Web: cpuCounter{Valid: true, Identity: "a", Usec: 2e6}}},
		{At: 20 * time.Second, CPU: &cpuSample{Web: cpuCounter{Valid: true, Identity: "a", Usec: 6e6}}},
	}
	var b bytes.Buffer
	writeCPUReport(&b, r)
	if !strings.Contains(b.String(), "| scheduler cycle 1 | flip web | 30.0% | 40.0% | 2 |") {
		t.Fatalf("cycle CPU missing: %s", b.String())
	}
}
