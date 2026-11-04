package main

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestUnexpectedStatusesComeByRequestAndMinute: every status a gate counts
// against the run, from intended traffic or not, is placed in its minute of
// the load clock with the server's error code, so a full queue's refusals,
// a missing snapshot and a proxy's 502 read apart. Statuses a gate expects,
// such as the resilience Recommendations' 429s, are left out.
func TestUnexpectedStatusesComeByRequestAndMinute(t *testing.T) {
	r := baseline()
	for i := 0; i < 3; i++ {
		r.Samples = append(r.Samples, sample{At: 705 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 503, Code: "server_busy"})
	}
	r.Samples = append(r.Samples,
		sample{At: 721 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceIdleRecommend, Status: 503, Code: "no_snapshot"},
		sample{At: 722 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceIdleRecommend, Status: 429, RetryAfter: "1"},
		sample{At: 765 * s, Phase: phaseRecovery, Kind: kindRecommend, Source: sourceIdleRecommend, Status: 502},
		sample{At: 770 * s, Phase: phaseRecovery, Kind: kindQuote, Source: sourceQuoteCache, Status: 0},
		sample{At: 775 * s, Phase: phaseRecovery, Kind: kindQuote, Source: sourceQuoteCache, Status: 422, Code: "invalid_item"},
	)
	got := evaluate(r).UnexpectedStatuses
	want := []statusMinute{
		{Kind: kindQuote, Minute: 12, Phases: []phase{phaseRecovery}, Statuses: map[answer]int{{0, ""}: 1, {422, "invalid_item"}: 1}},
		{Kind: kindRecommend, Minute: 11, Phases: []phase{phaseResilience}, Statuses: map[answer]int{{503, "server_busy"}: 3}},
		{Kind: kindRecommend, Minute: 12, Phases: []phase{phaseResilience, phaseRecovery}, Statuses: map[answer]int{{503, "no_snapshot"}: 1, {502, ""}: 1}},
	}
	if !slices.EqualFunc(got, want, func(a, b statusMinute) bool {
		return a.Kind == b.Kind && a.Minute == b.Minute && slices.Equal(a.Phases, b.Phases) && maps.Equal(a.Statuses, b.Statuses)
	}) {
		t.Errorf("unexpected statuses = %+v, want %+v", got, want)
	}
	if rep := evaluate(baseline()); len(rep.UnexpectedStatuses) != 0 {
		t.Errorf("baseline's unexpected statuses = %+v, want none", rep.UnexpectedStatuses)
	}
}

func TestErrorCodeIsTheBodysCodeWhereItHasOne(t *testing.T) {
	for body, want := range map[string]string{
		`{"detail":"try again","code":"server_busy"}`: "server_busy",
		`{"detail":"no code"}`:                        "",
		"<html>502 Bad Gateway</html>":                "",
		"":                                            "",
	} {
		if got := errorCode([]byte(body)); got != want {
			t.Errorf("errorCode(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestWriteReportShowsWhenEachUnexpectedStatusCame(t *testing.T) {
	r := baseline()
	r.Samples = append(r.Samples,
		sample{At: 705 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 503, Code: "server_busy"},
		sample{At: 706 * s, Phase: phaseResilience, Kind: kindRecommend, Source: sourceAbusive, Status: 503, Code: "server_busy"},
		sample{At: 765 * s, Phase: phaseRecovery, Kind: kindRecommend, Source: sourceIdleRecommend, Status: 502},
		sample{At: 770 * s, Phase: phaseRecovery, Kind: kindQuote, Source: sourceQuoteCache, Status: 0},
	)
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| Request | Minute of the load | Phases | Statuses |\n",
		"| quote | 12m | recovery | 0 x1 |\n",
		"| recommendation | 11m | resilience | 503 server_busy x2 |\n",
		"| recommendation | 12m | recovery | 502 x1 |\n",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}

	got.Reset()
	writeReport(&got, &runOutput{Results: baseline(), Report: evaluate(baseline())})
	if want := "No request had an unexpected status.\n"; !strings.Contains(got.String(), want) {
		t.Errorf("report does not contain %q:\n%s", want, got.String())
	}
}
