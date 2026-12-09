package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

var slowStarted = time.Date(2026, 10, 27, 14, 0, 0, 0, time.UTC)

func TestSlowRequestsReadsWaitsBehindFullWorkSlots(t *testing.T) {
	log := "[server] 2026/10/27 10:05:00 flip web: slow request GET /api/tax-config status=200 start=2026-10-27T14:05:00.120Z total=412.5ms work_wait=380.0ms run=32.5ms\n" +
		"[server] 2026/10/27 10:05:01 flip web: market pass scored in 1s: score 900ms\n" +
		"[server] 2026/10/27 10:05:06 flip web: slow request POST /api/characters/{character_id}/recommendations status=503 start=2026-10-27T14:05:01.000Z total=5004.0ms preflight_wait=2.0ms work_wait=5000.0ms run=2.0ms\n" +
		"[server] 2026/10/27 10:05:07 flip web: slow request GET /api/tax-config status=200 total=300.0ms work_wait=0.0ms run=300.0ms\n"
	want := []slowRequest{
		{Start: slowStarted.Add(5*time.Minute + 120*time.Millisecond), Route: "GET /api/tax-config", Status: 200,
			Total: 412500 * time.Microsecond, WorkWait: 380 * time.Millisecond, Run: 32500 * time.Microsecond},
		{Start: slowStarted.Add(5*time.Minute + time.Second), Route: "POST /api/characters/{character_id}/recommendations", Status: 503,
			Total: 5004 * time.Millisecond, WorkWait: 5 * time.Second, Run: 2 * time.Millisecond, PreflightWait: 2 * time.Millisecond, Preflight: true},
	}
	got := slowRequests(log)
	for i := range got {
		got[i].Start = got[i].Start.UTC()
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("slowRequests = %+v, want %+v (the line without a start is skipped)", got, want)
	}
}

func TestSlowSoakRequestsAreSummarizedByEndpoint(t *testing.T) {
	r := baseline()
	r.LoadStarted = slowStarted
	at := func(d time.Duration) time.Time { return slowStarted.Add(d) }
	r.SlowRequests = []slowRequest{
		{Start: at(-5 * s), Route: "GET /api/tax-config", WorkWait: ms(900), Run: ms(10)}, // setup
		{Start: at(50 * s), Route: "GET /api/tax-config", WorkWait: ms(700), Run: ms(10)}, // warm-up
		{Start: at(200 * s), Route: "GET /api/tax-config", WorkWait: ms(300), Run: ms(10)},
		{Start: at(201 * s), Route: "GET /api/tax-config", WorkWait: ms(100), Run: ms(30)},
		{Start: at(202 * s), Route: "GET /api/tax-config", WorkWait: ms(200), Run: ms(20)},
		{Start: at(600 * s), Route: "POST /api/characters/{character_id}/recommendations", PreflightWait: ms(5), Preflight: true, WorkWait: ms(400), Run: ms(250)},
		{Start: at(705 * s), Route: "GET /api/characters/{character_id}/slots", WorkWait: ms(260), Run: ms(1)}, // after the schedule
		{Start: at(210 * s), Route: "GET /api/me", WorkWait: ms(260), Run: ms(1)},
	}
	rep := evaluate(r)

	tax := rep.Slow["GET /api/tax-config"]
	if want := (slowSummary{N: 3, WorkWait: spread{ms(200), ms(300)}, Run: spread{ms(20), ms(30)}}); tax != want {
		t.Errorf("tax config = %+v, want %+v, without the setup and warm-up ones", tax, want)
	}
	rec := rep.Slow["POST /api/characters/{character}/recommendations"]
	if want := (slowSummary{N: 1, WorkWait: spread{ms(400), ms(400)}, PreflightWait: spread{ms(5), ms(5)}, Run: spread{ms(250), ms(250)}, Preflight: true}); rec != want {
		t.Errorf("Recommendation = %+v, want %+v", rec, want)
	}
	if n := rep.Slow["GET /api/characters/{character}/slots"].N; n != 1 {
		t.Errorf("slots = %d slow requests, want the one after the schedule ended", n)
	}
}

func TestSlowRequestsUseTheHostClockOffsetAtAPhaseBoundary(t *testing.T) {
	r := baseline()
	r.LoadStarted = slowStarted
	// The host is two seconds behind. This request began just after the
	// warm-up/soak boundary, although its host-clock timestamp is before it.
	r.HostClockOffset = -2 * s
	r.SlowRequests = []slowRequest{{
		Start:    slowStarted.Add(100*s + 100*time.Millisecond + r.HostClockOffset),
		Route:    "GET /api/tax-config",
		WorkWait: ms(300),
		Run:      ms(10),
	}}

	rep := evaluate(r)
	if got := rep.Slow["GET /api/tax-config"].N; got != 1 {
		t.Errorf("soak slow tax-config requests = %d, want 1 after correcting the host clock", got)
	}
}

func TestWriteReportRendersSlowRequests(t *testing.T) {
	r := baseline()
	r.LoadStarted = slowStarted
	r.SlowRequests = []slowRequest{
		{Start: slowStarted.Add(200 * s), Route: "GET /api/tax-config", WorkWait: ms(300), Run: ms(10)},
		{Start: slowStarted.Add(600 * s), Route: "POST /api/characters/{character_id}/recommendations", PreflightWait: ms(5), Preflight: true, WorkWait: ms(400), Run: ms(250)},
	}
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: evaluate(r)})
	for _, want := range []string{
		"| GET /api/tax-config | 1 | 300.0 ms / 300.0 ms | - | 10.0 ms / 10.0 ms |",
		"| GET /api/characters/{character}/slots | 0 | - | - | - |",
		"| POST /api/characters/{character}/recommendations | 1 | 400.0 ms / 400.0 ms | 5.0 ms / 5.0 ms | 250.0 ms / 250.0 ms |",
	} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}

func TestWriteReportSaysWhenSlowRequestsCannotBeRead(t *testing.T) {
	r := baseline()
	r.ServerLogUnobserved = "needs -ssh"
	rep := evaluate(r)
	var got bytes.Buffer
	writeReport(&got, &runOutput{Results: r, Report: rep})
	if want := "Slow soak requests by endpoint"; !strings.Contains(got.String(), want) {
		t.Fatalf("report has no slow-request section:\n%s", got.String())
	}
	for _, want := range []string{"Not measured: needs -ssh", "- where slow requests spent their time: needs -ssh"} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, got.String())
		}
	}
}
