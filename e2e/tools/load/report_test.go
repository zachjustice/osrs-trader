package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestWriteReportSummarizesRepresentativeWorkload(t *testing.T) {
	var got bytes.Buffer
	writeReport(&got, &runOutput{Options: defaultOptions()})

	_, run, _ := strings.Cut(got.String(), "### Run\n")
	run, _, _ = strings.Cut(run, "\n### ")
	_, summary, _ := strings.Cut(run, "- Representative: ")
	summary, _, _ = strings.Cut(summary, "\n")
	for _, want := range []string{
		"10 requests/s sustained; loads 8 cold Quotes then refreshes every 1m0s",
		"evidence on staggered Account timers every 5m0s plus 0–30s jitter",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("representative summary = %q, want %q", summary, want)
		}
	}
	for _, obsolete := range []string{"burst", "UTC boundaries"} {
		if strings.Contains(summary, obsolete) {
			t.Errorf("representative summary still mentions %q: %s", obsolete, summary)
		}
	}
}

func TestWriteReportRendersRequestLatencyBreakdownAndSlowestWindow(t *testing.T) {
	r := baseline()
	r.LoadStarted = time.Date(2026, 10, 27, 14, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		r.Samples = append(r.Samples, sample{
			At:      523*s + time.Duration(i)*s,
			Phase:   phaseSoak,
			Kind:    kindRecommend,
			Source:  sourceTopUp,
			Status:  200,
			Latency: ms(800),
		})
	}

	out := &runOutput{
		Results: r,
		Report:  evaluate(r),
		Statuses: map[phase]map[kind]map[int]int{
			phaseSoak: {
				kindLastBuy:   {200: 600},
				kindRecommend: {200: 5},
			},
			phaseResilience: {
				kindQuote:     {200: 1},
				kindRecommend: {200: 83, 429: 6},
			},
			phaseRecovery: {
				kindQuote: {200: 40},
			},
		},
	}
	var got bytes.Buffer
	writeReport(&got, out)

	for _, want := range []string{
		"| soak | last-buy | 600 | 40.0 ms | 200 x600 |",
		"| soak | recommendation | 5 | 800.0 ms | 200 x5 |",
		"| resilience | recommendation | 89 | 50.0 ms | 200 x83, 429 x6 |",
		"| recovery | quote | 40 | 30.0 ms | 200 x40 |",
		"Slowest 10s soak window: 8m40s - 8m50s into the load, from 2026-10-27T14:08:40Z; p95 800.0 ms over 15 requests (0 during a scheduler cycle or backup, 0 during a `flip collect` run); last-buy 10, recommendation 5",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportRendersBackupLatencyOnlyForASuccessfulBackup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backup  *backupRun
		wantRow bool
	}{
		{
			name:    "successful backup",
			backup:  &backupRun{Start: 400 * s, End: 409 * s},
			wantRow: true,
		},
		{
			name:   "failed backup",
			backup: &backupRun{Start: 400 * s, End: 409 * s, Err: "exit status 1"},
		},
		{name: "missing backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := baseline()
			r.Backup = tc.backup
			if r.Backup != nil && r.Backup.Err == "" {
				for i := range r.Samples {
					if r.Backup.Start <= r.Samples[i].At && r.Samples[i].At <= r.Backup.End {
						r.Samples[i].Latency = ms(900)
					}
				}
			}

			var got bytes.Buffer
			writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
			const prefix = "| p95 latency, soak, during the backup |"
			const row = "| p95 latency, soak, during the backup | 900.0 ms (10 requests) |"
			if tc.wantRow {
				if strings.Count(got.String(), row) != 1 || strings.Count(got.String(), prefix) != 1 {
					t.Errorf("report must contain exactly one backup row with the expected latency and request count:\n%s", got.String())
				}
			} else if strings.Contains(got.String(), prefix) {
				t.Errorf("report contains a backup row:\n%s", got.String())
			}
		})
	}
}

// TestWriteReportListsTheScorersCycles: the cycle lines come from the
// scorer's log with their log timestamps, and a scorer log that could not be
// read says why rather than reading as no cycles.
func TestWriteReportListsTheScorersCycles(t *testing.T) {
	r := baseline()
	r.ScorerCycles = []scorerCycle{
		{Line: "2026/10/29 11:24:10 flip scorer: market pass scored in 1s: score 900ms"},
		{Line: "2026/10/29 11:29:10 flip scorer: market pass failed in 2s: bulk fetch 2s"},
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Scheduler cycles in the scorer's log | 2 |",
		"Scheduler cycle stages from the scorer's log, in order:\n\n```\n" +
			"2026/10/29 11:24:10 flip scorer: market pass scored in 1s: score 900ms\n" +
			"2026/10/29 11:29:10 flip scorer: market pass failed in 2s: bulk fetch 2s\n```",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}

	r.ScorerCycles, r.ScorerLogUnobserved = nil, "needs -ssh to the host as root"
	got.Reset()
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Scheduler cycles in the scorer's log | not measured: needs -ssh to the host as root |",
		"- scheduler cycles in the scorer's log: needs -ssh to the host as root",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

// TestWriteReportShowsEachProcessAndTheSum: every sample and each peak
// names flip web's and the scorer's memory beside the sum the gates judge.
func TestWriteReportShowsEachProcessAndTheSum(t *testing.T) {
	r := baseline()
	r.RSS = []rssSample{
		withAt(bothProcesses(processMemory{KiB: 150 * 1024}, processMemory{KiB: 40 * 1024}), -60*s, setupSignIn),
		withAt(bothProcesses(processMemory{KiB: 160 * 1024, SwapKiB: 10 * 1024}, processMemory{KiB: 30 * 1024}), 101*s, ""),
		withAt(bothProcesses(processMemory{KiB: 170 * 1024}, processMemory{KiB: 280 * 1024, SwapKiB: 20 * 1024}), 350*s, ""),
		withAt(bothProcesses(processMemory{KiB: 165 * 1024}, processMemory{KiB: 35 * 1024}), 690*s, ""),
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Peak resident plus swapped memory during setup | 190.0 MiB (190.0 MiB resident + 0.0 MiB swapped); flip web 150.0 MiB, flip scorer 40.0 MiB (" + setupSignIn + ") |",
		"| Peak resident plus swapped memory under load | 470.0 MiB (450.0 MiB resident + 20.0 MiB swapped); flip web 170.0 MiB, flip scorer 300.0 MiB |",
		"as the sum = flip web + flip scorer",
		"\n  -1m0s  190.0 = 150.0 +  40.0  before load: " + setupSignIn + "\n",
		"\n  1m41s  200.0 = 170.0 +  30.0     5m50s  470.0 = 170.0 + 300.0    11m30s  200.0 = 165.0 +  35.0\n",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func withAt(m rssSample, at time.Duration, step string) rssSample {
	m.At, m.Step = at, step
	return m
}

func TestWriteReportShowsTheSetupPeakAndMarksSetupSamples(t *testing.T) {
	r := baseline()
	r.RSS = append([]rssSample{
		{At: -70 * s, KiB: 102_400, Step: setupProvision},
		{At: -60 * s, KiB: 557_260, Step: setupSignIn},
	}, r.RSS...)
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})

	for _, want := range []string{
		"| Peak resident plus swapped memory during setup | 544.2 MiB (544.2 MiB resident + 0.0 MiB swapped); flip web 0.0 MiB, flip scorer 0.0 MiB (" + setupSignIn + ") |",
		"| Peak resident plus swapped memory under load | 214.8 MiB (214.8 MiB resident + 0.0 MiB swapped);",
		"\n -1m10s  100.0 =   0.0 +   0.0  before load: " + setupProvision + "\n",
		"\n  -1m0s  544.2 =   0.0 +   0.0  before load: " + setupSignIn + "\n",
		"\n  1m30s   97.7 =   0.0 +   0.0     1m41s  195.3",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportResilienceOnlyIncludesWarmupInDisplayedLoadPeak(t *testing.T) {
	r := baseline()
	delete(r.Phases, phaseSoak)
	r.RSS = []rssSample{
		{At: -s, KiB: 600_000, Step: setupSignIn},
		{At: 50 * s, KiB: 400_000},
		{At: 720 * s, KiB: 220_000},
		{At: 770 * s, KiB: 210_000},
	}
	rep := evaluate(r)
	if rep.ResiliencePeak.total() != 220_000 {
		t.Fatalf("resilience gate peak = %d KiB, want 220000", rep.ResiliencePeak.total())
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: rep})
	for _, want := range []string{
		"| Peak resident plus swapped memory under load | 390.6 MiB (390.6 MiB resident + 0.0 MiB swapped);",
		"| Soak resident plus swapped memory, compared for growth | not measured: no representative soak in this run |",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportShowsResidentAndSwappedMemoryAtEachPeak(t *testing.T) {
	r := baseline()
	r.RSS = []rssSample{
		{At: -60 * s, KiB: 300 * 1024, SwapKiB: 20 * 1024, Step: setupSignIn},
		{At: 101 * s, KiB: 449 * 1024, SwapKiB: 193 * 1024},
		{At: 690 * s, KiB: 400 * 1024, SwapUnknown: true},
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Peak resident plus swapped memory during setup | 320.0 MiB (300.0 MiB resident + 20.0 MiB swapped);",
		"| Peak resident plus swapped memory under load | 642.0 MiB (449.0 MiB resident + 193.0 MiB swapped);",
		"| Soak resident plus swapped memory, first -> last | 642.0 MiB at 1m41s -> 400.0 MiB at 11m30s; swapped memory unknown, judged on resident memory alone |",
		"| Soak resident plus swapped memory, compared for growth | 642.0 MiB at 1m41s -> 400.0 MiB at 11m30s (-37.7%); swapped memory unknown, judged on resident memory alone |",
		"\n  1m41s  642.0 =",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}

	r.RSS = []rssSample{{At: 101 * s, KiB: 400 * 1024, SwapUnknown: true}}
	got.Reset()
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	if want := "| Peak resident plus swapped memory under load | 400.0 MiB (400.0 MiB resident + unknown swapped);"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}

func TestWriteReportShowsTheSoakEndsAndTheSamplesComparedForGrowth(t *testing.T) {
	r := cycleSoak(func(time.Duration) int64 { return 150_000 })
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Soak resident plus swapped memory, first -> last | 195.3 MiB at 1m40s -> 293.0 MiB at 11m30s |",
		"| Soak resident plus swapped memory, compared for growth | 146.5 MiB at 2m20s -> 146.5 MiB at 11m20s (+0.0%) |",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}

	r.RSS = r.RSS[:2]
	got.Reset()
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	if want := "| Soak resident plus swapped memory, compared for growth | not measured: no eligible soak sample near each end outside a scheduler cycle or the backup |"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}

func TestWriteReportGatesEachEndpointAndCountsDecisionsSentAsRecommendations(t *testing.T) {
	r := withEveryEndpoint(baseline())
	for i := 0; i < 3; i++ {
		r.Samples = append(r.Samples, sample{At: 200*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindRecommend, Planned: kindDecision, Source: sourceInteraction, Status: 200, Latency: ms(10)})
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Planned Decisions sent as Recommendations, no advice with an item yet | soak 3 of 23; recovery 0 of 20 |",
		"| p95 latency, soak, POST /api/characters/{character}/recommendations | <= 500 ms | 20.0 ms over 23 requests | PASS |",
		"| p95 latency, soak, POST /api/characters/{character}/decisions | <= 250 ms | 20.0 ms over 20 requests; 3 of 23 planned Decisions went out as Recommendations | PASS |",
		"| p95 latency, recovery, GET /api/tax-config | <= 250 ms | 20.0 ms over 20 requests | PASS |",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
	if strings.Contains(got.String(), "normal") {
		t.Errorf("report still reports a normal p95:\n%s", got.String())
	}
}

func TestWriteReportShowsP95ForUnmeasuredEndpoint(t *testing.T) {
	r := baseline()
	for i := 0; i < endpointMinRequests-1; i++ {
		r.Samples = append(r.Samples, sample{At: 200*s + time.Duration(i)*s, Phase: phaseSoak, Kind: kindTaxConfig, Source: sourceTaxConfig, Status: 200, Latency: ms(10)})
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	want := "| p95 latency, soak, GET /api/tax-config | <= 250 ms | 10.0 ms over 19 requests | NOT MEASURED |"
	if !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}

func TestWriteReportNamesThePreferencesTheLoadRanUnder(t *testing.T) {
	r := baseline()
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	want := "- Personal preferences, set on every Account before the load: default horizon 480 minutes, min_profit_per_slot 0, min_net_margin 0, empty blacklist\n"
	if !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}

// TestWriteReportShowsARunThatSentNoDecisions: when no Account was ever
// served advice with an item, every planned Decision went out as a
// Recommendation and the Decision endpoint is unmeasured, not passed.
func TestWriteReportShowsARunThatSentNoDecisions(t *testing.T) {
	r := baseline()
	for _, p := range []phase{phaseSoak, phaseRecovery} {
		iv := r.Phases[p]
		for i := 0; i < 4; i++ {
			r.Samples = append(r.Samples, sample{At: iv.From + time.Duration(i)*s, Phase: p, Kind: kindRecommend, Planned: kindDecision, Source: sourceInteraction, Status: 200, Latency: ms(10)})
		}
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Planned Decisions sent as Recommendations, no advice with an item yet | soak 4 of 4; recovery 4 of 4 |",
		"| p95 latency, soak, POST /api/characters/{character}/decisions | <= 250 ms | 0.0 ms over 0 requests; 4 of 4 planned Decisions went out as Recommendations | NOT MEASURED |",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}
