package web

// generations.go installs the market generations flip scorer publishes
// (ADR 0021). flip web scores nothing itself: its loader reads the
// generation file at startup, before the server answers, and then installs
// each replacement it finds through the Store, rotating the on-demand Quote
// cache as it goes. It reads and writes no journal row.

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// MarketSnapshotIntervalSeconds is the scorer's cycle cadence
// (Config.MarketInterval's default). flip web judges freshness by its own
// copy of it: a generation's Snapshots are refused, and /health is
// unavailable, once the generation is snapshot.MaxAgeIntervals of it old.
const MarketSnapshotIntervalSeconds = 300

// generationPoll is how often the loader looks for a replaced generation
// file: one stat, so a new generation is served within a second of its
// publication. A shorter market interval, which only the hermetic e2e seam
// sets, polls four times per interval instead.
const generationPoll = time.Second

// snapshotClockMs is the clock Market Snapshot freshness is judged by, in
// Unix milliseconds: clock.Now, the same FLIP_NOW-controlled clock every
// other market time comes from.
func snapshotClockMs() int64 { return int64(clock.Now() * 1000) }

// generationLoader is where the server finds generations, and which file it
// last read there.
type generationLoader struct {
	dir  string
	poll time.Duration

	mu sync.Mutex
	// seen is the generation file last read, installed or refused, so a poll
	// that finds the same file reads nothing and logs nothing.
	seen os.FileInfo
	// failure is the last error opening the file, so one that persists is
	// logged once rather than every poll.
	failure string
}

func newGenerationLoader(dir string, interval time.Duration) *generationLoader {
	if dir == "" {
		return nil
	}
	return &generationLoader{dir: dir, poll: min(generationPoll, interval/4)}
}

// LoadGeneration installs the generation directory's current generation if
// the file has been replaced since the last load, and reports why it could
// not read one. No published generation yet is not an error.
//
// An unreadable generation -- an unknown format version, a truncated or
// corrupt file -- installs nothing and is logged once. The generation
// already installed keeps serving until it ages out under the two-interval
// rule, exactly as if the scorer had stopped. A generation that is not
// newer than the installed one is dropped by the Store and logged.
//
// Exported so a test can feed a generation through the loader without
// waiting for a poll. A no-op without a generation directory.
func (s *Server) LoadGeneration() error {
	l := s.generations
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	path := snapshot.GenerationPath(l.dir)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		l.failure = ""
		return nil
	}
	var info os.FileInfo
	if err == nil {
		defer f.Close()
		info, err = f.Stat()
	}
	if err != nil {
		if msg := err.Error(); msg != l.failure {
			l.failure = msg
			s.logger.Printf("flip web: read generation: %v", err)
		}
		return err
	}
	l.failure = ""
	// A publication renames a new file over the old one, so the same file
	// with the same size and time is the generation already read.
	if l.seen != nil && os.SameFile(l.seen, info) && l.seen.ModTime().Equal(info.ModTime()) && l.seen.Size() == info.Size() {
		return nil
	}
	l.seen = info

	g, err := snapshot.ReadGeneration(f)
	if err != nil {
		s.logger.Printf("flip web: refused generation file %s: %v", path, err)
		return err
	}
	s.mu.Lock()
	installed := s.snapshots.Install(g)
	if installed {
		s.recordGenerationLocked(s.snapshots.View())
	}
	s.mu.Unlock()
	if !installed {
		s.logger.Printf("flip web: ignored generation %d in %s: not newer than the installed generation %d",
			g.Number, path, s.snapshots.View().Generation())
		return nil
	}
	// The on-demand Quote results evaluated against the generation this one
	// replaces are dropped with it.
	s.quoteEvals.rotate(g.Number)
	s.logger.Printf("flip web: installed generation %d", g.Number)
	return nil
}

// ServableGeneration reports the number of dir's current generation when a
// flip web of this build, started now, would serve every one of tiers from
// it, and otherwise why not: no generation, one it cannot read (another
// format version included), a failed or partial cycle, or one too old to
// serve. It judges with the Store's own rules, at an interval like
// Config.MarketInterval, and installs nothing.
//
// A deploy asks it through `flip scorer ready` with the release's binary
// before restarting flip web, so the restarted server answers from that
// generation at once (docs/deployment.md).
func ServableGeneration(dir string, tiers []int, interval time.Duration) (uint64, error) {
	if interval <= 0 {
		interval = MarketSnapshotIntervalSeconds * time.Second
	}
	g, err := snapshot.LoadGeneration(dir)
	if err != nil {
		return 0, err
	}
	store := snapshot.NewStore(tiers, interval, snapshotClockMs)
	store.Install(g)
	view := store.View()
	for _, tier := range tiers {
		if _, err := view.Lookup(tier); err != nil {
			return 0, err
		}
	}
	return g.Number, nil
}

// StartGenerationLoader loads the current generation, if any, and then
// returns a stop function after starting a loop that installs each
// replacement it notices. The caller starts serving only after it returns,
// so a restart answers from the last generation the scorer published while
// that generation is still fresh. The caller must invoke stop on shutdown.
// Without a generation directory it does nothing.
func (s *Server) StartGenerationLoader(ctx context.Context) (stop func()) {
	if s.generations == nil {
		return func() {}
	}
	_ = s.LoadGeneration()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.generations.poll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// LoadGeneration logs what it refuses; the next poll
				// tries again.
				_ = s.LoadGeneration()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
