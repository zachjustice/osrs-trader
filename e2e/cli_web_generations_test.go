package e2e

// flip web installs the generations flip scorer publishes and scores nothing
// itself (ADR 0021), driven as the two compiled processes a deployment runs.
// A restarted server answers from the last generation at once; a stopped
// scorer's last generation ages out after two intervals; an unreadable
// generation installs nothing; and flip web needs no market.db at all.
//
// The tests that age a generation run under a mutable FLIP_NOW: both
// processes read it, so the scorer stamps its generation with the clock and
// flip web judges it by the same clock.

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// generationIntervalSeconds is the scorer's default interval, which these
// tests leave alone so no second cycle runs while they look.
const generationIntervalSeconds = 300

const generationsBody = `{"active_offers":[],"gold":1000000,"slots":8}`

// recommendationStatus is one new Recommendation request's status and body.
func recommendationStatus(t *testing.T, client *http.Client, baseURL string) (int, string) {
	t.Helper()
	status, raw, _ := recommendationsCall{client: client, baseURL: baseURL, body: generationsBody, key: newIdempotencyKey(t)}.send(t)
	return status, raw
}

// expectMarketUnavailable asserts Recommendations and /health both answer
// 503 now, and that the administrator detail names the scheduler state and
// market reason.
func expectMarketUnavailable(t *testing.T, step string, user, admin *http.Client, baseURL, scheduler, market string) {
	t.Helper()
	if status, raw := recommendationStatus(t, user, baseURL); status != http.StatusServiceUnavailable || !strings.Contains(raw, market) {
		t.Errorf("%s: Recommendations = %d %s, want 503 naming %s", step, status, raw, market)
	}
	h := getHealth(t, admin, baseURL, "", nil)
	detail, _ := h.body["admin"].(map[string]any)
	if h.status != http.StatusServiceUnavailable || detail == nil || detail["scheduler"] != scheduler || detail["market"] != market {
		t.Errorf("%s: GET /health = %d %v, want 503 with scheduler %s and market %s", step, h.status, h.body, scheduler, market)
	}
}

// expectMarketAvailable asserts Recommendations and /health both answer 200
// now, without waiting.
func expectMarketAvailable(t *testing.T, step string, user, admin *http.Client, baseURL string) {
	t.Helper()
	if status, raw := recommendationStatus(t, user, baseURL); status != http.StatusOK {
		t.Errorf("%s: Recommendations = %d %s, want 200", step, status, raw)
	}
	if h := getHealth(t, admin, baseURL, "", nil); h.status != http.StatusOK {
		t.Errorf("%s: GET /health = %d %v, want 200", step, h.status, h.body)
	}
}

// waitForMarket waits until Recommendations and /health both answer 200.
func waitForMarket(t *testing.T, user, admin *http.Client, baseURL string) {
	t.Helper()
	waitForSnapshot(t, user, baseURL, generationsBody)
	waitForHealth(t, admin, baseURL, http.StatusOK)
}

// startGenerationsWeb starts flip web and its scorer against the recorded
// market under clock, and waits until the first generation is served.
func startGenerationsWeb(t *testing.T, w *harness.Workdir, fw *harness.FakeWiki, clock *harness.MutableClock) (proc *harness.WebProcess, user, admin *http.Client) {
	t.Helper()
	proc = w.StartWeb(t, map[string]string{"FLIP_API_BASE": fw.BaseURL(), "FLIP_NOW": clock.EnvValue()})
	user = loginFollowing(t, proc, recEmailA)
	admin = loggedInClient(t, proc, recEmailAdm)
	waitForMarket(t, user, admin, proc.BaseURL)
	return proc, user, admin
}

func TestWebRestartAnswersFromTheExistingGenerationBeforeTheNextCycle(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc, user, admin := startGenerationsWeb(t, w, fw, clock)
	published := w.WaitForPublishedGeneration(t, proc.Scorer, 1, scorerWait)
	fetched := fw.Requests()
	scorer := proc.Scorer

	proc = proc.Restart(t)
	// Not polled: the first request the restarted server answers is served
	// from the generation it loaded at startup.
	expectMarketAvailable(t, "right after the restart", user, admin, proc.BaseURL)
	if !strings.Contains(proc.Stderr(), "installed generation "+strconv.FormatUint(published, 10)) {
		t.Errorf("the restarted server did not log installing generation %d:\n%s", published, proc.Output())
	}

	if got := w.PublishedGeneration(t); got != published {
		t.Errorf("published generation = %d after the restart, want %d: no new cycle ran", got, published)
	}
	if got := fw.Requests(); got != fetched {
		t.Errorf("market API requests = %d after the restart, want %d: flip web fetched the market itself", got, fetched)
	}
	select {
	case <-scorer.Exited():
		t.Fatalf("restarting flip web stopped the scorer:\n%s", scorer.Output())
	default:
	}
}

func TestWebMarketAgesOutWithoutTheScorerAndRecoversWhenItRestarts(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc, user, admin := startGenerationsWeb(t, w, fw, clock)
	published := w.WaitForPublishedGeneration(t, proc.Scorer, 1, scorerWait)
	proc.Scorer.Stop()

	clock.Set(t, marketFixtureNow+2*generationIntervalSeconds)
	expectMarketAvailable(t, "exactly two intervals on", user, admin, proc.BaseURL)
	clock.Set(t, marketFixtureNow+2*generationIntervalSeconds+1)
	expectMarketUnavailable(t, "past two intervals", user, admin, proc.BaseURL, "stalled", "stale")

	scorer := w.StartScorer(t, fw.BaseURL(), 0, map[string]string{"FLIP_NOW": clock.EnvValue()})
	if got := w.WaitForPublishedGeneration(t, scorer, published+1, scorerWait); got <= published {
		t.Fatalf("restarted scorer published generation %d, want above %d", got, published)
	}
	waitForMarket(t, user, admin, proc.BaseURL)
}

// An unreadable generation installs nothing. The running server keeps the
// generation it had, which ages out as if the scorer had stopped; a
// restarted server has none at all. Either way flip web is unavailable until
// the scorer publishes a readable one.
func TestWebIsUnavailableFromAnUnreadableGenerationUntilTheNextReadableOne(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func([]byte) []byte{
		// The four bytes after the file's 8-byte magic name its format
		// revision; no reader knows this one.
		"unknown format version": func(raw []byte) []byte {
			out := append([]byte(nil), raw...)
			copy(out[8:12], []byte{0xff, 0xff, 0xff, 0xff})
			return out
		},
		"truncated": func(raw []byte) []byte { return append([]byte(nil), raw[:len(raw)/2]...) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := seedRecommendationsWorkdir(t)
			fw := harness.NewFakeWiki(t, "testdata/wiki")
			clock := harness.NewMutableClock(t, w, marketFixtureNow)
			proc, user, admin := startGenerationsWeb(t, w, fw, clock)
			published := w.WaitForPublishedGeneration(t, proc.Scorer, 1, scorerWait)
			proc.Scorer.Stop()
			spoilGeneration(t, w, spoil)

			waitForLog(t, proc, "refused generation file")
			expectMarketAvailable(t, "the refused file left the installed generation", user, admin, proc.BaseURL)
			clock.Set(t, marketFixtureNow+2*generationIntervalSeconds+1)
			expectMarketUnavailable(t, "the installed generation aged out", user, admin, proc.BaseURL, "stalled", "stale")

			proc = proc.Restart(t)
			expectMarketUnavailable(t, "restarted over the unreadable file", user, admin, proc.BaseURL, "starting", "not_ready")
			if !strings.Contains(proc.Stderr(), "refused generation file") {
				t.Errorf("the restarted server did not log the refusal:\n%s", proc.Output())
			}

			scorer := w.StartScorer(t, fw.BaseURL(), 0, map[string]string{"FLIP_NOW": clock.EnvValue()})
			w.WaitForPublishedGeneration(t, scorer, published+1, scorerWait)
			waitForMarket(t, user, admin, proc.BaseURL)
		})
	}
}

// flip web opens no market.db: with the scorer in a working directory of
// its own, publishing into flip web's generation directory, flip web serves
// Recommendations and on-demand Quotes and never creates one.
func TestWebServesWithoutAMarketDB(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	market := harness.NewWorkdir(t)
	config, err := os.ReadFile(w.Path("config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(market.Path("config.yaml"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	market.StartScorer(t, fw.BaseURL(), marketFixtureNow, map[string]string{"FLIP_GENERATION_DIR": w.GenerationDir()})
	proc := w.StartWebAloneAt(t, harness.FreeLoopbackAddr(t), map[string]string{
		"FLIP_API_BASE": fw.BaseURL(),
		"FLIP_NOW":      strconv.FormatFloat(marketFixtureNow, 'f', -1, 64),
	})
	a := loginFollowing(t, proc, recEmailA)
	waitForSnapshot(t, a, proc.BaseURL, generationsBody)

	outside := mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen)
	if outside.Name != "Nature rune" || outside.rejection() != "prefilter" || outside.Buy == nil || *outside.Buy != 144 ||
		*outside.Sell != 150 || *outside.FullQty != 18_000 || *outside.Qty != 6_944 {
		t.Errorf("on-demand Quote = %+v, want Nature rune priced from the generation's measurement", outside)
	}
	if got := fw.TimeseriesRequests(quoteNature, "5m"); got != 1 {
		t.Errorf("Nature rune's history fetched %d times, want one on-demand evaluation", got)
	}

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(w.DBPath() + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("flip web's working directory holds %s (stat err %v)", filepath.Base(w.DBPath()+suffix), err)
		}
	}
	if _, err := os.Stat(market.DBPath()); err != nil {
		t.Errorf("the scorer's market.db: %v; want the scorer to have scored from its own", err)
	}
}

// spoilGeneration replaces w's generation file with spoil's version of it,
// through a rename as a publication does.
func spoilGeneration(t *testing.T, w *harness.Workdir, spoil func([]byte) []byte) {
	t.Helper()
	path := filepath.Join(w.GenerationDir(), "current")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(w.GenerationDir(), ".spoiled")
	if err := os.WriteFile(tmp, spoil(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// waitForLog waits until proc has logged want.
func waitForLog(t *testing.T, proc interface {
	Stderr() string
	Output() string
}, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(proc.Stderr(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("process never logged %q:\n%s", want, proc.Output())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// A partial scorer publication is installed as one unavailable generation,
// while the administrator's last usable score stays on the prior complete one.
func TestWebHealthReportsPartialPublishedGeneration(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc, user, admin := startGenerationsWeb(t, w, fw, clock)
	published := w.WaitForPublishedGeneration(t, proc.Scorer, 1, scorerWait)
	proc.Scorer.Stop()
	before := getHealth(t, admin, proc.BaseURL, "", nil)
	beforeAdmin, _ := before.body["admin"].(map[string]any)
	if beforeAdmin == nil {
		t.Fatalf("initial administrator health = %v", before.body)
	}
	// The e2e module drives the root module's snapshot fixture publisher as
	// a separate process, just as it drives the compiled server.
	cmd := exec.Command("go", "run", "./internal/snapshot/testdata/partialgen", w.GenerationDir())
	cmd.Dir = ".."
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish partial generation: %v: %s", err, raw)
	}
	var number uint64
	var started, completed int64
	if _, err := fmt.Sscan(string(raw), &number, &started, &completed); err != nil {
		t.Fatalf("partial generation times %q: %v", raw, err)
	}
	if number != published+1 {
		t.Fatalf("partial generation number = %d, want %d", number, published+1)
	}
	waitForLog(t, proc, "installed generation "+strconv.FormatUint(number, 10))
	expectMarketUnavailable(t, "partial published generation", user, admin, proc.BaseURL, "partial", "partial_tick")
	h := getHealth(t, admin, proc.BaseURL, "", nil)
	detail, _ := h.body["admin"].(map[string]any)
	if detail["last_scored_at_ms"] != beforeAdmin["last_scored_at_ms"] ||
		detail["tick_started_at_ms"] != float64(started) ||
		detail["tick_completed_at_ms"] != float64(completed) {
		t.Errorf("partial generation times = %v, want retained score %v and cycle %d..%d",
			detail, beforeAdmin["last_scored_at_ms"], started, completed)
	}
}
