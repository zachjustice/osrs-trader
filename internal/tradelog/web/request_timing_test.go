package web

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// slowRequestLines returns the slow-request lines logged to logs, each as
// its route pattern and key=value fields.
func slowRequestLines(t *testing.T, logs *bytes.Buffer) []slowLine {
	t.Helper()
	var out []slowLine
	for _, line := range strings.Split(logs.String(), "\n") {
		_, rest, ok := strings.Cut(line, slowRequestPrefix)
		if !ok {
			continue
		}
		l := slowLine{raw: line, fields: map[string]string{}}
		var pattern []string
		for _, tok := range strings.Fields(rest) {
			if k, v, ok := strings.Cut(tok, "="); ok {
				l.fields[k] = v
			} else {
				pattern = append(pattern, tok)
			}
		}
		l.pattern = strings.Join(pattern, " ")
		out = append(out, l)
	}
	return out
}

type slowLine struct {
	raw     string
	pattern string
	fields  map[string]string
}

func (l slowLine) duration(t *testing.T, field string) time.Duration {
	t.Helper()
	v, ok := l.fields[field]
	if !ok {
		t.Fatalf("line %q has no %s", l.raw, field)
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		t.Fatalf("line %q: %s: %v", l.raw, field, err)
	}
	return d
}

func requireOneSlowLine(t *testing.T, logs *bytes.Buffer) slowLine {
	t.Helper()
	lines := slowRequestLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("slow-request lines = %d, want 1:\n%s", len(lines), logs.String())
	}
	return lines[0]
}

// requireSplit checks the line's times add up: run is what the waits leave
// of the total.
func requireSplit(t *testing.T, l slowLine, waits ...string) {
	t.Helper()
	sum := l.duration(t, "run")
	for _, w := range waits {
		sum += l.duration(t, w)
	}
	if diff := l.duration(t, "total") - sum; diff < -time.Millisecond || diff > time.Millisecond {
		t.Fatalf("line %q: total is not the waits plus run", l.raw)
	}
	if _, err := time.Parse(time.RFC3339Nano, l.fields["start"]); err != nil {
		t.Fatalf("line %q: start: %v", l.raw, err)
	}
}

func timedSecureServer(t *testing.T) (*Server, *bytes.Buffer) {
	s := secureTestServer(t)
	var logs bytes.Buffer
	s.logger = log.New(&logs, "", 0)
	return s, &logs
}

func TestFastRequestLogsNoTiming(t *testing.T) {
	s, logs := timedSecureServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if lines := slowRequestLines(t, logs); len(lines) != 0 {
		t.Fatalf("a fast request logged %q", lines[0].raw)
	}
}

func TestSlowRequestLogsItsWaitBehindFullWorkSlots(t *testing.T) {
	s, logs := timedSecureServer(t)
	s.inFlight = newInFlightBound(1, 1, time.Minute)
	s.inFlight.slots <- struct{}{}
	done := serveAsync(s.SecureHandler(), secureRequest(http.MethodGet, "/api/tax-config?item=4151"))
	waitQueued(t, s.inFlight, 1)
	time.Sleep(slowRequestThreshold + 50*time.Millisecond)
	s.inFlight.release()
	if rr := <-done; rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}

	l := requireOneSlowLine(t, logs)
	if l.pattern != "GET /api/tax-config" || l.fields["status"] != "200" {
		t.Fatalf("line = %q, want the route pattern and status 200", l.raw)
	}
	if strings.Contains(l.raw, "4151") || strings.Contains(l.raw, "item") {
		t.Fatalf("line %q carries the query string", l.raw)
	}
	if _, ok := l.fields["preflight_wait"]; ok {
		t.Fatalf("line %q has a preflight wait for a request with no preflight", l.raw)
	}
	if wait := l.duration(t, "work_wait"); wait < slowRequestThreshold {
		t.Fatalf("work_wait = %s, want the time behind the full slots", wait)
	}
	requireSplit(t, l, "work_wait")
}

func TestRequestRefusedBusyAfterWaitingLogsItsWait(t *testing.T) {
	s, logs := timedSecureServer(t)
	s.inFlight = newInFlightBound(1, 1, slowRequestThreshold+50*time.Millisecond)
	s.inFlight.slots <- struct{}{}
	defer s.inFlight.release()
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/me"))
	requireBusy(t, rr)

	l := requireOneSlowLine(t, logs)
	if l.pattern != "GET /api/me" || l.fields["status"] != "503" {
		t.Fatalf("line = %q, want GET /api/me refused 503", l.raw)
	}
	if wait := l.duration(t, "work_wait"); wait < slowRequestThreshold {
		t.Fatalf("work_wait = %s, want the wait before the refusal", wait)
	}
	requireSplit(t, l, "work_wait")
}

func TestSlowRecommendationLogsBothWaitsAndNoCharacter(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	f.s.inFlight = newInFlightBound(1, 1, time.Minute)
	f.s.inFlight.slots <- struct{}{}
	f.logs.Reset()
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body) }()
	waitQueued(t, f.s.inFlight, 1)
	time.Sleep(slowRequestThreshold + 50*time.Millisecond)
	f.s.inFlight.release()
	if rr := <-done; rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}

	l := requireOneSlowLine(t, f.logs)
	if l.pattern != "POST /api/characters/{character_id}/recommendations" || l.fields["status"] != "200" {
		t.Fatalf("line = %q, want the Recommendation route pattern and 200", l.raw)
	}
	if character := characterOf(recOwnerA); strings.Contains(l.raw, character) || strings.Contains(l.raw, string(recOwnerA)) {
		t.Fatalf("line %q names the Account or Character", l.raw)
	}
	if wait := l.duration(t, "work_wait"); wait < slowRequestThreshold {
		t.Fatalf("work_wait = %s, want the time behind the full slots", wait)
	}
	requireSplit(t, l, "work_wait", "preflight_wait")
}

// lockedBuffer is a log destination a test may read while requests write.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// admissionLines is every work-admission line logged so far, without its
// prefix.
func (b *lockedBuffer) admissionLines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, line := range strings.Split(b.buf.String(), "\n") {
		if _, rest, ok := strings.Cut(line, workAdmissionPrefix); ok {
			out = append(out, rest)
		}
	}
	return out
}

func TestWorkAdmissionLogNamesEachRequestAsItTakesASlotOrQueues(t *testing.T) {
	s := secureTestServer(t)
	logs := &lockedBuffer{}
	s.logger = log.New(logs, "", 0)
	s.logWorkAdmissions = true
	s.inFlight = newInFlightBound(1, 1, time.Minute)

	s.inFlight.slots <- struct{}{}
	done := serveAsync(s.SecureHandler(), secureRequest(http.MethodGet, "/api/tax-config?item=4151"))
	waitQueued(t, s.inFlight, 1)
	// The line is written when the request queues, before it has a slot.
	if got, want := logs.admissionLines(), []string{"GET /api/tax-config work=queued"}; !slices.Equal(got, want) {
		t.Fatalf("lines while queued = %q, want %q", got, want)
	}
	s.inFlight.release()
	if rr := <-done; rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}

	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	want := []string{"GET /api/tax-config work=queued", "GET /api/tax-config work=running"}
	if got := logs.admissionLines(); !slices.Equal(got, want) {
		t.Fatalf("lines = %q, want one per request, %q", got, want)
	}
}

func TestWorkAdmissionLogIsOffByDefault(t *testing.T) {
	s := secureTestServer(t)
	logs := &lockedBuffer{}
	s.logger = log.New(logs, "", 0)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if lines := logs.admissionLines(); len(lines) != 0 {
		t.Fatalf("admission lines = %q, want none unless enabled", lines)
	}
}
