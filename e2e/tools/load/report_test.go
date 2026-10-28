package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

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
		"Slowest 10s soak window: 8m40s - 8m50s into the load, from 2026-10-27T14:08:40Z; p95 800.0 ms over 15 requests (0 during a scheduler cycle or backup); last-buy 10, recommendation 5",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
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
		"| Peak resident memory during setup | 544.2 MiB (" + setupSignIn + ") |",
		"| Peak resident memory under load | 214.8 MiB |",
		"\n -1m10s   100.0  before load: " + setupProvision + "\n",
		"\n  -1m0s   544.2  before load: " + setupSignIn + "\n",
		"\n  1m30s    97.7     1m41s   195.3",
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
	if rep.ResiliencePeakKiB != 220_000 {
		t.Fatalf("resilience gate peak = %d KiB, want 220000", rep.ResiliencePeakKiB)
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: rep})
	if want := "| Peak resident memory under load | 390.6 MiB |"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}
