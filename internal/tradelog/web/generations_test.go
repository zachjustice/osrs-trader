package web

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// cycler is a test market's tier scoring: the generation a flip scorer cycle
// would publish.
type cycler interface {
	Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation
}

// runCycle publishes m's next generation into s's generation directory, as
// flip scorer does, and has s's loader install it. It returns the cycle's
// own error: a failed cycle is published and installed like any other.
func runCycle(t testing.TB, s *Server, m cycler) error {
	t.Helper()
	g := publishCycle(t, s.generations.dir, s.cfg.TradeHorizonMinutes, m)
	if err := s.LoadGeneration(); err != nil {
		t.Fatalf("load generation %d: %v", g.Number, err)
	}
	return g.Err
}

// publishCycle publishes m's next generation into dir and returns it.
func publishCycle(t testing.TB, dir string, tiers []int, m cycler) snapshot.Generation {
	t.Helper()
	last, err := snapshot.LastPublished(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := m.Cycle(context.Background(), last+1, tiers)
	if err := snapshot.PublishGeneration(dir, g); err != nil {
		t.Fatalf("publish generation %d: %v", g.Number, err)
	}
	return g
}

// replaceGenerationFile replaces dir's generation file with what edit makes
// of its bytes, through a rename as a publication does.
func replaceGenerationFile(t *testing.T, dir string, edit func([]byte) []byte) {
	t.Helper()
	path := snapshot.GenerationPath(dir)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, ".edited")
	if err := os.WriteFile(tmp, edit(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// unknownVersion rewrites the format revision, which follows the 8-byte
// magic, to one no reader knows.
func unknownVersion(raw []byte) []byte {
	out := bytes.Clone(raw)
	copy(out[8:12], []byte{0xff, 0xff, 0xff, 0xff})
	return out
}

func truncated(raw []byte) []byte { return bytes.Clone(raw[:len(raw)/2]) }

// loaderServer is a server over its own generation directory whose log a
// test can read.
func loaderServer(t *testing.T, dir string) (*Server, *bytes.Buffer) {
	t.Helper()
	cfg := config.Default()
	var logs bytes.Buffer
	s := mustNewServer(t, Config{
		JournalPath:   journaltest.Fresh(t, createFreshJournal),
		Cfg:           &cfg,
		GenerationDir: dir,
		Logger:        log.New(&logs, "", 0),
	})
	return s, &logs
}

func TestGenerationLoaderInstallsTheCurrentGenerationBeforeReturning(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	market := &snapshotMarket{baseMs: int64(clock.Now() * 1000)}
	publishCycle(t, dir, cfg.TradeHorizonMinutes, market)
	publishCycle(t, dir, cfg.TradeHorizonMinutes, market)

	s, logs := loaderServer(t, dir)
	stop := s.StartGenerationLoader(context.Background())
	defer stop()
	// No wait: the generation a restarted server finds is installed before
	// it serves anything.
	for _, tier := range cfg.TradeHorizonMinutes {
		snap, err := s.snapshots.Lookup(tier)
		if err != nil || snap.Generation() != 2 {
			t.Fatalf("tier %d right after start = %v, %v; want generation 2", tier, snap, err)
		}
	}
	if !strings.Contains(logs.String(), "installed generation 2") {
		t.Errorf("log does not record the install:\n%s", logs)
	}
}

func TestGenerationLoaderStartsWithNoGenerationPublished(t *testing.T) {
	s, logs := loaderServer(t, filepath.Join(t.TempDir(), "never-created"))
	stop := s.StartGenerationLoader(context.Background())
	defer stop()
	if got := lookupReason(t, s, 30); got != snapshot.ReasonNotReady {
		t.Errorf("with nothing published: %s, want %s", got, snapshot.ReasonNotReady)
	}
	if logs.Len() != 0 {
		t.Errorf("nothing published is not worth a log line:\n%s", logs)
	}
}

func TestGenerationLoaderNoticesAReplacedFile(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	market := &snapshotMarket{baseMs: int64(clock.Now() * 1000)}
	s := mustNewServer(t, Config{
		JournalPath:    journaltest.Fresh(t, createFreshJournal),
		Cfg:            &cfg,
		GenerationDir:  dir,
		MarketInterval: 200 * time.Millisecond,
	})
	stop := s.StartGenerationLoader(context.Background())
	defer stop()

	for want := uint64(1); want <= 3; want++ {
		publishCycle(t, dir, cfg.TradeHorizonMinutes, market)
		deadline := time.Now().Add(5 * time.Second)
		for s.snapshots.View().Generation() != want {
			if time.Now().After(deadline) {
				t.Fatalf("generation %d was never installed; installed %d", want, s.snapshots.View().Generation())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestGenerationLoaderPollsWithinASecond(t *testing.T) {
	for interval, want := range map[time.Duration]time.Duration{
		MarketSnapshotIntervalSeconds * time.Second: time.Second,
		2 * time.Second: 500 * time.Millisecond,
	} {
		if got := newGenerationLoader("dir", interval).poll; got != want {
			t.Errorf("interval %s polls every %s, want %s", interval, got, want)
		}
	}
	if newGenerationLoader("", time.Second) != nil {
		t.Error("no generation directory still built a loader")
	}
}

// An unreadable generation installs nothing: the generation already
// installed keeps serving and ages out under the two-interval rule, and the
// next readable generation is installed.
func TestGenerationLoaderRefusesAnUnreadableGeneration(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testing.T, string)
		want error
	}{
		{"unknown format version", func(t *testing.T, dir string) { replaceGenerationFile(t, dir, unknownVersion) }, snapshot.ErrUnknownFormat},
		{"truncated", func(t *testing.T, dir string) { replaceGenerationFile(t, dir, truncated) }, snapshot.ErrTruncated},
		{"oversized", func(t *testing.T, dir string) {
			if err := os.Truncate(snapshot.GenerationPath(dir), (64<<20)+1); err != nil {
				t.Fatal(err)
			}
		}, snapshot.ErrGenerationTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setHealthClock(t, 0)
			dir := t.TempDir()
			s, logs := loaderServer(t, dir)
			market := &healthMarket{}
			if err := runCycle(t, s, market); err != nil {
				t.Fatal(err)
			}

			publishCycle(t, dir, s.cfg.TradeHorizonMinutes, market)
			tc.edit(t, dir)
			if err := s.LoadGeneration(); !errors.Is(err, tc.want) {
				t.Fatalf("LoadGeneration: %v, want %v", err, tc.want)
			}
			if got := s.snapshots.View().Generation(); got != 1 {
				t.Errorf("installed generation = %d, want generation 1 still installed", got)
			}
			if got := s.schedulerHealth(); got != schedulerOK {
				t.Errorf("scheduler right after the refusal = %s, want ok until generation 1 ages out", got)
			}
			// The same file is read, and logged, once.
			if err := s.LoadGeneration(); err != nil {
				t.Errorf("reloading the refused file: %v", err)
			}
			if got := strings.Count(logs.String(), "refused generation file"); got != 1 {
				t.Errorf("refusal logged %d times, want once:\n%s", got, logs)
			}

			setHealthClock(t, snapshot.MaxAgeIntervals*MarketSnapshotIntervalSeconds*time.Second+time.Second)
			if got := lookupReason(t, s, 30); got != snapshot.ReasonStale {
				t.Errorf("two intervals on: %s, want %s", got, snapshot.ReasonStale)
			}
			if got := s.schedulerHealth(); got != schedulerStalled {
				t.Errorf("scheduler two intervals on = %s, want stalled", got)
			}

			if err := runCycle(t, s, market); err != nil {
				t.Fatal(err)
			}
			if got := s.snapshots.View().Generation(); got != 3 {
				t.Errorf("installed generation = %d after a readable one, want 3", got)
			}
			if _, err := s.snapshots.Lookup(30); err != nil || s.schedulerHealth() != schedulerOK {
				t.Errorf("after the next readable generation: %v, scheduler %s", err, s.schedulerHealth())
			}
		})
	}
}

// A generation numbered no higher than the installed one -- a scorer whose
// record of published numbers was lost -- is not installed, and says so.
func TestGenerationLoaderIgnoresAnOlderGeneration(t *testing.T) {
	dir := t.TempDir()
	s, logs := loaderServer(t, dir)
	market := &snapshotMarket{baseMs: int64(clock.Now() * 1000)}
	publishCycle(t, dir, s.cfg.TradeHorizonMinutes, market)
	publishCycle(t, dir, s.cfg.TradeHorizonMinutes, market)
	if err := s.LoadGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	publishCycle(t, dir, s.cfg.TradeHorizonMinutes, market)
	if err := s.LoadGeneration(); err != nil {
		t.Fatal(err)
	}
	if got := s.snapshots.View().Generation(); got != 2 {
		t.Errorf("installed generation = %d, want 2 kept", got)
	}
	if !strings.Contains(logs.String(), "ignored generation 1") {
		t.Errorf("log does not name the ignored generation:\n%s", logs)
	}
}

// ServableGeneration answers whether a server started now would serve every
// configured tier from the directory's current generation, by the rules the
// loader and Recommendations apply.
func TestServableGeneration(t *testing.T) {
	cfg := config.Default()
	tiers := cfg.TradeHorizonMinutes
	interval := MarketSnapshotIntervalSeconds * time.Second
	publish := func(t *testing.T, market cycler, edit func([]byte) []byte) string {
		t.Helper()
		setHealthClock(t, 0)
		dir := t.TempDir()
		publishCycle(t, dir, tiers, market)
		publishCycle(t, dir, tiers, market)
		if edit != nil {
			replaceGenerationFile(t, dir, edit)
		}
		return dir
	}

	t.Run("a fresh scored generation", func(t *testing.T) {
		dir := publish(t, &healthMarket{}, nil)
		if n, err := ServableGeneration(dir, tiers, interval); err != nil || n != 2 {
			t.Errorf("ServableGeneration = %d, %v; want generation 2", n, err)
		}
	})
	t.Run("no generation published", func(t *testing.T) {
		_, err := ServableGeneration(filepath.Join(t.TempDir(), "never-created"), tiers, interval)
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("ServableGeneration = %v, want not exist", err)
		}
	})
	t.Run("a format this build cannot read", func(t *testing.T) {
		_, err := ServableGeneration(publish(t, &healthMarket{}, unknownVersion), tiers, interval)
		if !errors.Is(err, snapshot.ErrUnknownFormat) {
			t.Errorf("ServableGeneration = %v, want %v", err, snapshot.ErrUnknownFormat)
		}
	})
	unavailable := func(t *testing.T, err error, want snapshot.Reason) {
		t.Helper()
		var u *snapshot.UnavailableError
		if !errors.As(err, &u) || u.Reason != want {
			t.Errorf("ServableGeneration = %v, want %s", err, want)
		}
	}
	t.Run("a failed cycle", func(t *testing.T) {
		market := &healthMarket{}
		market.fail.Store(true)
		_, err := ServableGeneration(publish(t, market, nil), tiers, interval)
		unavailable(t, err, snapshot.ReasonSchedulerError)
	})
	t.Run("a generation two intervals old", func(t *testing.T) {
		dir := publish(t, &healthMarket{}, nil)
		setHealthClock(t, snapshot.MaxAgeIntervals*interval+time.Second)
		_, err := ServableGeneration(dir, tiers, interval)
		unavailable(t, err, snapshot.ReasonStale)
	})
}
