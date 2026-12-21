package backtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// This file is an env-gated EXPERIMENT DRIVER, not an ordinary regression
// test. It exists because the shipped trade-horizon tiers expose only H=S,
// while a trustworthy horizon experiment must vary the buy and sell windows
// independently. Without SWEEP_HORIZON_MATRIX_OUT it skips before opening the
// operator's databases.
//
// Run the causal experiment from the repository root with:
//
//	SWEEP_HORIZON_MATRIX_OUT=/private/tmp/horizon-matrix \
//	go test ./internal/backtest -run TestSweepIndependentHorizonMatrix \
//	  -count=1 -timeout 8h -v
//
// Set SWEEP_HORIZON_MATRIX_UNIVERSE=top-volume to run the matched compatibility
// control. The default and primary experiment is the causal prefilter universe.
// Completed cells are reused only when identity.json is byte-identical to the
// requested identity and result.json still decodes.

const (
	envHorizonMatrixOut      = "SWEEP_HORIZON_MATRIX_OUT"
	envHorizonMatrixUniverse = "SWEEP_HORIZON_MATRIX_UNIVERSE"
	envHorizonMatrixWorkers  = "SWEEP_HORIZON_MATRIX_WORKERS"
	// horizonMatrixVersion is in every cell's identity: bump it whenever a
	// cached result.json would no longer decode into the same Result, so a
	// stale cell is measured again rather than reused.
	horizonMatrixVersion = 2
	horizonMatrixTopN    = 200
	defaultMatrixWorkers = 2
	maxMatrixWorkers     = 4
)

var horizonMatrixWindows = []float64{0.25, 0.5, 1.5, 2, 2.5, 3}

type horizonMatrixSpan struct {
	Name           string `json:"name"`
	StartTS        int64  `json:"start_ts"`
	LastDecisionTS int64  `json:"last_decision_ts"`
	EndTS          int64  `json:"end_ts"`
}

var horizonMatrixSpans = []horizonMatrixSpan{
	// The originally proposed starts (1786591500 and 1787441100) align with
	// the shipped diagonal's buy steps but not with every buy step in this
	// matrix. DB replay filters an existing grid rather than re-anchoring it
	// at --start-ts, so those starts would have produced different reported
	// StartTS values for H=1.5/2.5/3 and violated the experiment's own hard
	// invariant. These are the nearest later points on the common 30h grid.
	// Moving span 2's cap/end by the same four hours keeps both decision spans
	// equal at 226h, leaves a 14h separation, and preserves 3h outcome slack.
	{Name: "span-1", StartTS: 1786598700, LastDecisionTS: 1787412300, EndTS: 1787444700},
	{Name: "span-2", StartTS: 1787462700, LastDecisionTS: 1788276300, EndTS: 1788308700},
}

type horizonMatrixCoverage struct {
	FirstTS             int64   `json:"first_ts"`
	LastTS              int64   `json:"last_ts"`
	WindowCount         int64   `json:"window_count"`
	ExpectedWindowCount int64   `json:"expected_window_count"`
	Coverage            float64 `json:"coverage"`
}

type horizonMatrixIdentity struct {
	Version           int               `json:"version"`
	Commit            string            `json:"commit"`
	DriverSHA256      string            `json:"driver_sha256"`
	Span              horizonMatrixSpan `json:"span"`
	HorizonHours      float64           `json:"horizon_hours"`
	SellWindowHours   float64           `json:"sell_window_hours"`
	Source            string            `json:"source"`
	Universe          string            `json:"universe"`
	TopN              int               `json:"top_n"`
	RankByScore       bool              `json:"rank_by_score"`
	RelativeTouch     bool              `json:"relative_touch"`
	WideGrid          bool              `json:"wide_grid"`
	RecencyCoupling   string            `json:"recency_coupling"`
	ResolvedDataEndTS int64             `json:"resolved_data_end_ts"`
	ResolvedConfig    map[string]any    `json:"resolved_config"`
}

type horizonMatrixCell struct {
	Identity horizonMatrixIdentity `json:"identity"`
	Result   Result                `json:"result"`
	Reused   bool                  `json:"-"`
	Elapsed  float64               `json:"elapsed_seconds,omitempty"`
}

type horizonMatrixCellSummary struct {
	Span              string  `json:"span"`
	HorizonHours      float64 `json:"horizon_hours"`
	SellWindowHours   float64 `json:"sell_window_hours"`
	Cycles            int     `json:"cycles"`
	Total             float64 `json:"total"`
	SlotHours         float64 `json:"slot_hours"`
	GPPerSlotH        float64 `json:"gp_per_slot_h"`
	MaxDrawdown       float64 `json:"max_drawdown"`
	RealBuyTouch      float64 `json:"real_buy_touch"`
	MeanBuyFrac       float64 `json:"mean_buy_frac"`
	RealSellTouch     float64 `json:"real_sell_touch"`
	MeanSellFrac      float64 `json:"mean_sell_frac"`
	StartTS           int64   `json:"start_ts"`
	EndTS             int64   `json:"end_ts"`
	LastDecisionTS    int64   `json:"last_decision_ts"`
	MaxWindowTS       int64   `json:"max_window_ts"`
	UniverseSize      int     `json:"universe_size"`
	UniverseSHA256    string  `json:"universe_sha256,omitempty"`
	AdmissionFirst    int64   `json:"admission_first_epoch,omitempty"`
	AdmissionLast     int64   `json:"admission_last_epoch,omitempty"`
	AdmissionEpochs   int     `json:"admission_epochs,omitempty"`
	AdmissionMinItems int     `json:"admission_min_items,omitempty"`
	AdmissionMaxItems int     `json:"admission_max_items,omitempty"`
	AdmissionSHA256   string  `json:"admission_sha256,omitempty"`
}

type horizonMatrixPooled struct {
	HorizonHours    float64 `json:"horizon_hours"`
	SellWindowHours float64 `json:"sell_window_hours"`
	Total           float64 `json:"total"`
	SlotHours       float64 `json:"slot_hours"`
	GPPerSlotH      float64 `json:"gp_per_slot_h"`
}

type horizonMatrixSummary struct {
	Version     int                        `json:"version"`
	Commit      string                     `json:"commit"`
	GeneratedAt string                     `json:"generated_at"`
	Universe    string                     `json:"universe"`
	TopN        int                        `json:"top_n"`
	Workers     int                        `json:"workers"`
	Coverage    horizonMatrixCoverage      `json:"coverage"`
	Windows     []float64                  `json:"windows"`
	Spans       []horizonMatrixSpan        `json:"spans"`
	Cells       []horizonMatrixCellSummary `json:"cells"`
	Pooled      []horizonMatrixPooled      `json:"pooled"`
}

type horizonMatrixSetup struct {
	OutDir       string
	Root         string
	Commit       string
	DriverSHA256 string
	Universe     UniverseMode
	UniverseName string
	Workers      int
	BaseConfig   *config.Config
	Coverage     horizonMatrixCoverage
	ResolvedEnds map[string]int64
}

func TestSweepIndependentHorizonMatrix(t *testing.T) {
	setup := loadHorizonMatrixSetup(t)
	specs := make([]horizonMatrixIdentity, 0, len(horizonMatrixSpans)*len(horizonMatrixWindows)*len(horizonMatrixWindows))
	for _, span := range horizonMatrixSpans {
		for _, h := range horizonMatrixWindows {
			for _, s := range horizonMatrixWindows {
				arm := cloneHorizonMatrixConfig(setup.BaseConfig)
				arm.HorizonHours = h
				arm.SellWindowHours = s
				specs = append(specs, horizonMatrixIdentity{
					Version: horizonMatrixVersion, Commit: setup.Commit, DriverSHA256: setup.DriverSHA256,
					Span: span, HorizonHours: h, SellWindowHours: s,
					Source: string(SourceDB), Universe: setup.UniverseName, TopN: horizonMatrixTopN,
					RankByScore: true, RelativeTouch: false, WideGrid: false,
					RecencyCoupling:   "shipped: each leg's recency half-life equals that leg's window",
					ResolvedDataEndTS: setup.ResolvedEnds[span.Name],
					ResolvedConfig:    config.ToJSONMap(arm),
				})
			}
		}
	}

	cells := runHorizonMatrix(t, setup, specs)
	report, err := publishHorizonMatrix(setup, cells)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + report)
}

// publishHorizonMatrix writes summary.json and summary.md only for a matrix
// that passes verifyHorizonMatrix; the renderer assumes every requested cell
// is present exactly once.
func publishHorizonMatrix(setup horizonMatrixSetup, cells []horizonMatrixCell) (string, error) {
	if err := verifyHorizonMatrix(setup.Universe, cells); err != nil {
		return "", fmt.Errorf("matrix invariant failed; refusing to write summary: %w", err)
	}
	summary := summarizeHorizonMatrix(setup, cells)
	if err := writeJSONAtomic(filepath.Join(setup.OutDir, "summary.json"), summary); err != nil {
		return "", err
	}
	report := renderHorizonMatrixSummary(summary)
	if err := writeFileAtomic(filepath.Join(setup.OutDir, "summary.md"), []byte(report)); err != nil {
		return "", err
	}
	return report, nil
}

func loadHorizonMatrixSetup(t *testing.T) horizonMatrixSetup {
	t.Helper()
	outDir := os.Getenv(envHorizonMatrixOut)
	if outDir == "" {
		t.Skip("backtest: set SWEEP_HORIZON_MATRIX_OUT to run the independent horizon matrix")
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	universeName := os.Getenv(envHorizonMatrixUniverse)
	if universeName == "" {
		universeName = "prefilter"
	}
	var universe UniverseMode
	switch universeName {
	case "prefilter":
		universe = UniversePrefilter
	case "top-volume":
		universe = UniverseTopVolume
	default:
		t.Fatalf("%s must be prefilter or top-volume, got %q", envHorizonMatrixUniverse, universeName)
	}

	workers := defaultMatrixWorkers
	if raw := os.Getenv(envHorizonMatrixWorkers); raw != "" {
		workers, err = strconv.Atoi(raw)
		if err != nil || workers < 1 || workers > maxMatrixWorkers {
			t.Fatalf("%s must be an integer from 1 through %d, got %q", envHorizonMatrixWorkers, maxMatrixWorkers, raw)
		}
	}

	cfg, err := config.LoadConfig(filepath.Join(root, "config.yaml"), config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath = resolveHorizonMatrixPath(root, cfg.DBPath)
	cfg.JournalPath = resolveHorizonMatrixPath(root, cfg.JournalPath)
	cfg.CacheDir = resolveHorizonMatrixPath(root, cfg.CacheDir)

	commitBytes, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("resolve experiment commit: %v", err)
	}
	driverPath := filepath.Join(root, "internal", "backtest", "sweep_horizon_matrix_test.go")
	driverBytes, err := os.ReadFile(driverPath)
	if err != nil {
		t.Fatal(err)
	}
	driverSum := sha256.Sum256(driverBytes)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cov, err := st.DerivedCoverageSummary(0)
	if err != nil {
		t.Fatal(err)
	}
	if cov.FirstTS == nil || cov.LastTS == nil {
		t.Fatal("market database is empty")
	}
	resolvedEnds := make(map[string]int64, len(horizonMatrixSpans))
	for _, span := range horizonMatrixSpans {
		resolved, err := st.LatestCollectedTimestampAtOrBefore(span.EndTS)
		if err != nil {
			t.Fatal(err)
		}
		if resolved == nil {
			t.Fatalf("%s has no collected data at or before end_ts=%d", span.Name, span.EndTS)
		}
		resolvedEnds[span.Name] = *resolved
		widestClose := span.LastDecisionTS + int64(6*3600)
		if widestClose > span.EndTS {
			t.Fatalf("%s: 3h buy + 3h sell closes at %d, after end_ts=%d", span.Name, widestClose, span.EndTS)
		}
		if *resolved < widestClose {
			t.Fatalf("%s: collected data resolves only through %d, before widest close %d", span.Name, *resolved, widestClose)
		}
		firstWholeHour := ceilToHour(*cov.FirstTS)
		minimumCycleStart := firstWholeHour + int64(evaluate.PrefilterWindowHours*3600)
		if evalStart := *cov.FirstTS + int64(evaluate.LookbackHours*3600); evalStart > minimumCycleStart {
			minimumCycleStart = evalStart
		}
		for _, h := range horizonMatrixWindows {
			arm := cloneHorizonMatrixConfig(cfg)
			arm.HorizonHours = h
			arm.SellWindowHours = h // S does not affect the left-grid anchor.
			start, last := span.StartTS, span.LastDecisionTS
			grid, err := buildDecisionGrid(*cov.FirstTS, *resolved, arm, &start, &last, &minimumCycleStart, true)
			if err != nil {
				t.Fatalf("%s H=%g preflight: %v", span.Name, h, err)
			}
			if grid.CycleStarts[0] != span.StartTS {
				t.Fatalf("%s H=%g preflight StartTS=%d, want common start %d", span.Name, h, grid.CycleStarts[0], span.StartTS)
			}
		}
	}
	decisionHours := horizonMatrixSpans[0].LastDecisionTS - horizonMatrixSpans[0].StartTS
	if got := horizonMatrixSpans[1].LastDecisionTS - horizonMatrixSpans[1].StartTS; got != decisionHours {
		t.Fatalf("decision spans are unequal: %ds and %ds", decisionHours, got)
	}
	if horizonMatrixSpans[1].StartTS-horizonMatrixSpans[0].LastDecisionTS < int64(6*3600) {
		t.Fatal("span decision periods are not separated by the widest 6h outcome")
	}

	return horizonMatrixSetup{
		OutDir: absOut, Root: root, Commit: strings.TrimSpace(string(commitBytes)),
		DriverSHA256: hex.EncodeToString(driverSum[:]), Universe: universe, UniverseName: universeName,
		Workers: workers, BaseConfig: cfg,
		Coverage: horizonMatrixCoverage{
			FirstTS: *cov.FirstTS, LastTS: *cov.LastTS, WindowCount: cov.WindowCount,
			ExpectedWindowCount: cov.ExpectedWindowCount, Coverage: cov.Coverage,
		},
		ResolvedEnds: resolvedEnds,
	}
}

func resolveHorizonMatrixPath(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func cloneHorizonMatrixConfig(src *config.Config) *config.Config {
	dst := *src
	dst.BlacklistIDs = append([]int64(nil), src.BlacklistIDs...)
	dst.Holdings = append([]config.Holding(nil), src.Holdings...)
	dst.TradeHorizonMinutes = append([]int(nil), src.TradeHorizonMinutes...)
	return &dst
}

func runHorizonMatrix(t *testing.T, setup horizonMatrixSetup, specs []horizonMatrixIdentity) []horizonMatrixCell {
	t.Helper()
	cells := make([]horizonMatrixCell, len(specs))
	var mu sync.Mutex
	next, completed := 0, 0
	var firstErr error
	var wg sync.WaitGroup

	worker := func() {
		defer wg.Done()
		for {
			mu.Lock()
			if firstErr != nil || next >= len(specs) {
				mu.Unlock()
				return
			}
			i := next
			next++
			mu.Unlock()

			spec := specs[i]
			t.Logf("starting %s H=%g S=%g (%s)", spec.Span.Name, spec.HorizonHours, spec.SellWindowHours, spec.Universe)
			cell, err := runHorizonMatrixCell(setup, spec)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s H=%g S=%g: %w", spec.Span.Name, spec.HorizonHours, spec.SellWindowHours, err)
				}
				mu.Unlock()
				return
			}
			cells[i] = cell
			mu.Lock()
			completed++
			done := completed
			mu.Unlock()
			state := "measured"
			if cell.Reused {
				state = "reused"
			}
			t.Logf("%s %s H=%g S=%g: %d/%d, %.1f gp/slot-hr (%.1fs)",
				state, spec.Span.Name, spec.HorizonHours, spec.SellWindowHours,
				done, len(specs), realizedRate(&cell.Result), cell.Elapsed)
		}
	}

	for i := 0; i < setup.Workers; i++ {
		wg.Add(1)
		go worker()
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	return cells
}

func runHorizonMatrixCell(setup horizonMatrixSetup, identity horizonMatrixIdentity) (horizonMatrixCell, error) {
	dir := filepath.Join(setup.OutDir, identity.Span.Name,
		fmt.Sprintf("H-%s_S-%s", matrixFloat(identity.HorizonHours), matrixFloat(identity.SellWindowHours)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return horizonMatrixCell{}, err
	}
	wantIdentity, err := marshalJSON(identity)
	if err != nil {
		return horizonMatrixCell{}, err
	}
	identityPath := filepath.Join(dir, "identity.json")
	resultPath := filepath.Join(dir, "result.json")
	if gotIdentity, err := os.ReadFile(identityPath); err == nil && string(gotIdentity) == string(wantIdentity) {
		var result Result
		if gotResult, err := os.ReadFile(resultPath); err == nil && json.Unmarshal(gotResult, &result) == nil {
			return horizonMatrixCell{Identity: identity, Result: result, Reused: true}, nil
		}
	}

	arm := cloneHorizonMatrixConfig(setup.BaseConfig)
	arm.HorizonHours = identity.HorizonHours
	arm.SellWindowHours = identity.SellWindowHours
	startTS, endTS, lastDecisionTS := identity.Span.StartTS, identity.Span.EndTS, identity.Span.LastDecisionTS
	started := time.Now()
	result, err := Run(context.Background(), arm, Options{
		Source: SourceDB, Universe: setup.Universe, TopN: horizonMatrixTopN,
		StartTS: &startTS, EndTS: &endTS, LastDecisionTS: &lastDecisionTS,
		RankByScore: true,
	})
	if err != nil {
		var insufficient *InsufficientDataError
		if errors.As(err, &insufficient) {
			return horizonMatrixCell{}, fmt.Errorf("pinned span refused: %w", err)
		}
		return horizonMatrixCell{}, err
	}
	if err := writeJSONAtomic(resultPath, result); err != nil {
		return horizonMatrixCell{}, err
	}
	// Identity is written last. An interruption can therefore leave an unused
	// result, but never a matching identity beside a partial/stale result.
	if err := writeFileAtomic(identityPath, wantIdentity); err != nil {
		return horizonMatrixCell{}, err
	}
	return horizonMatrixCell{
		Identity: identity, Result: *result, Elapsed: time.Since(started).Seconds(),
	}, nil
}

func verifyHorizonMatrix(universe UniverseMode, cells []horizonMatrixCell) error {
	if err := verifyRequestedHorizonMatrix(universe, cells); err != nil {
		return err
	}
	return verifyHorizonMatrixComparability(universe, cells)
}

// verifyRequestedHorizonMatrix checks what the per-span cell count cannot:
// that, with that count, each span holds every requested buy/sell pair exactly
// once; that each cell's grid is exactly the one its buy window steps out from
// the common start; and that each market identifier present is non-empty. A
// duplicate in place of a missing pair, or an unrequested window, keeps the
// count at 36.
func verifyRequestedHorizonMatrix(universe UniverseMode, cells []horizonMatrixCell) error {
	requested := make(map[float64]bool, len(horizonMatrixWindows))
	for _, w := range horizonMatrixWindows {
		requested[w] = true
	}
	type pair struct{ h, s float64 }
	seen := make(map[string]map[pair]bool, len(horizonMatrixSpans))
	for _, span := range horizonMatrixSpans {
		seen[span.Name] = make(map[pair]bool, len(horizonMatrixWindows)*len(horizonMatrixWindows))
	}
	for _, cell := range cells {
		id := cell.Identity
		label := fmt.Sprintf("%s H=%g S=%g", id.Span.Name, id.HorizonHours, id.SellWindowHours)
		spanSeen, ok := seen[id.Span.Name]
		if !ok {
			return fmt.Errorf("%s is not a requested span", label)
		}
		if !requested[id.HorizonHours] || !requested[id.SellWindowHours] {
			return fmt.Errorf("%s is not a requested buy/sell pair", label)
		}
		p := pair{id.HorizonHours, id.SellWindowHours}
		if spanSeen[p] {
			return fmt.Errorf("%s appears more than once", label)
		}
		spanSeen[p] = true

		r := cell.Result
		// The replay steps from StartTS by the buy window while a start is at
		// or before the cap, so the final start and the count are both fixed.
		stepS := int64(id.HorizonHours * 3600)
		steps := (id.Span.LastDecisionTS - id.Span.StartTS) / stepS
		if want := id.Span.StartTS + steps*stepS; r.EndTS != want {
			return fmt.Errorf("%s EndTS=%d, want final grid start %d", label, r.EndTS, want)
		}
		if want := int(steps) + 1; r.Cycles != want {
			return fmt.Errorf("%s Cycles=%d, want %d grid starts", label, r.Cycles, want)
		}
		if r.UniverseSHA256 != nil && *r.UniverseSHA256 == "" {
			return fmt.Errorf("%s has an empty universe identity hash", label)
		}
		if universe == UniversePrefilter && r.Admission != nil && r.Admission.SHA256 == "" {
			return fmt.Errorf("%s has an empty admission identity hash", label)
		}
	}
	return nil
}

// verifyHorizonMatrixComparability checks that the cells of each span were
// measured over the same span, universe and admission, with realized
// Slot-hour results to compare.
func verifyHorizonMatrixComparability(universe UniverseMode, cells []horizonMatrixCell) error {
	if len(cells) != len(horizonMatrixSpans)*len(horizonMatrixWindows)*len(horizonMatrixWindows) {
		return fmt.Errorf("got %d cells, want %d", len(cells), len(horizonMatrixSpans)*len(horizonMatrixWindows)*len(horizonMatrixWindows))
	}
	bySpan := make(map[string][]horizonMatrixCell)
	for _, cell := range cells {
		bySpan[cell.Identity.Span.Name] = append(bySpan[cell.Identity.Span.Name], cell)
	}
	for _, span := range horizonMatrixSpans {
		spanCells := bySpan[span.Name]
		if len(spanCells) != len(horizonMatrixWindows)*len(horizonMatrixWindows) {
			return fmt.Errorf("%s has %d cells, want 36", span.Name, len(spanCells))
		}
		ref := spanCells[0].Result
		if universe == UniversePrefilter && ref.Admission == nil {
			return fmt.Errorf("%s reference cell has no causal admission summary", span.Name)
		}
		if ref.UniverseSHA256 == nil {
			return fmt.Errorf("%s reference cell has no universe identity hash", span.Name)
		}
		for _, cell := range spanCells {
			r := cell.Result
			label := fmt.Sprintf("%s H=%g S=%g", span.Name, cell.Identity.HorizonHours, cell.Identity.SellWindowHours)
			if cell.Identity.Span != span {
				return fmt.Errorf("%s identity span differs from requested span", label)
			}
			if r.StartTS != span.StartTS {
				return fmt.Errorf("%s StartTS=%d, want %d", label, r.StartTS, span.StartTS)
			}
			if r.LastDecisionTS != span.LastDecisionTS {
				return fmt.Errorf("%s LastDecisionTS=%d, want %d", label, r.LastDecisionTS, span.LastDecisionTS)
			}
			if r.StepHours != cell.Identity.HorizonHours {
				return fmt.Errorf("%s StepHours=%g, want %g", label, r.StepHours, cell.Identity.HorizonHours)
			}
			if r.EndTS > span.LastDecisionTS || r.EndTS <= span.LastDecisionTS-int64(r.StepHours*3600) {
				return fmt.Errorf("%s EndTS=%d does not land within one buy-window step of cap %d", label, r.EndTS, span.LastDecisionTS)
			}
			if r.MaxWindowTS > span.EndTS {
				return fmt.Errorf("%s MaxWindowTS=%d exceeds common end_ts=%d", label, r.MaxWindowTS, span.EndTS)
			}
			// Both universe checks are kept on purpose. UniverseSize is the
			// count of the schedule's union and UniverseSHA256 is the ordered
			// schedule itself, so the size alone would pass two arms that
			// offered the same items to different hours; the hash alone would
			// report a difference without saying how big the universes were.
			if r.UniverseSize != ref.UniverseSize {
				return fmt.Errorf("%s UniverseSize=%d, reference=%d", label, r.UniverseSize, ref.UniverseSize)
			}
			if r.UniverseSHA256 == nil {
				return fmt.Errorf("%s has no universe identity hash", label)
			}
			if *r.UniverseSHA256 != *ref.UniverseSHA256 {
				return fmt.Errorf("%s UniverseSHA256=%s, reference=%s", label, *r.UniverseSHA256, *ref.UniverseSHA256)
			}
			if r.Economics.OccupiedSlotHours <= 0 || r.Economics.RealizedGPPerSlotHour == nil {
				return fmt.Errorf("%s occupied Slot-hours %g is not positive, so its realized gp/slot-hr is unavailable",
					label, r.Economics.OccupiedSlotHours)
			}
			if universe == UniversePrefilter {
				if r.Admission == nil {
					return fmt.Errorf("%s has no causal admission summary", label)
				}
				if *r.Admission != *ref.Admission {
					return fmt.Errorf("%s admission summary differs from reference: %+v != %+v", label, *r.Admission, *ref.Admission)
				}
			} else if r.Admission != nil {
				return fmt.Errorf("%s top-volume control unexpectedly has an admission schedule", label)
			}
		}
		// Holding buy H fixed must produce the same decision grid for every S.
		// Cycle counts across DIFFERENT H values are intentionally not compared.
		for _, h := range horizonMatrixWindows {
			var hRef *Result
			for i := range spanCells {
				cell := &spanCells[i]
				if cell.Identity.HorizonHours != h {
					continue
				}
				if hRef == nil {
					hRef = &cell.Result
					continue
				}
				if cell.Result.Cycles != hRef.Cycles || cell.Result.EndTS != hRef.EndTS {
					return fmt.Errorf("%s H=%g decision grid changes with sell window", span.Name, h)
				}
			}
		}
	}
	return nil
}

func summarizeHorizonMatrix(setup horizonMatrixSetup, cells []horizonMatrixCell) horizonMatrixSummary {
	summary := horizonMatrixSummary{
		Version: horizonMatrixVersion, Commit: setup.Commit,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339), Universe: setup.UniverseName,
		TopN: horizonMatrixTopN, Workers: setup.Workers, Coverage: setup.Coverage,
		Windows: append([]float64(nil), horizonMatrixWindows...),
		Spans:   append([]horizonMatrixSpan(nil), horizonMatrixSpans...),
	}
	for _, cell := range cells {
		r := cell.Result
		c := horizonMatrixCellSummary{
			Span: cell.Identity.Span.Name, HorizonHours: cell.Identity.HorizonHours,
			SellWindowHours: cell.Identity.SellWindowHours, Cycles: r.Cycles,
			Total: r.Total, SlotHours: r.Economics.OccupiedSlotHours,
			MaxDrawdown: r.MaxDrawdown, RealBuyTouch: r.RealBuyTouch, MeanBuyFrac: r.MeanBuyFrac,
			RealSellTouch: r.RealSellTouch, MeanSellFrac: r.MeanSellFrac,
			StartTS: r.StartTS, EndTS: r.EndTS, LastDecisionTS: r.LastDecisionTS,
			MaxWindowTS: r.MaxWindowTS, UniverseSize: r.UniverseSize,
		}
		if rate := r.Economics.RealizedGPPerSlotHour; rate != nil {
			c.GPPerSlotH = *rate
		}
		if r.UniverseSHA256 != nil {
			c.UniverseSHA256 = *r.UniverseSHA256
		}
		if r.Admission != nil {
			c.AdmissionFirst, c.AdmissionLast = r.Admission.FirstEpoch, r.Admission.LastEpoch
			c.AdmissionEpochs = r.Admission.Epochs
			c.AdmissionMinItems, c.AdmissionMaxItems = r.Admission.MinItems, r.Admission.MaxItems
			c.AdmissionSHA256 = r.Admission.SHA256
		}
		summary.Cells = append(summary.Cells, c)
	}
	for _, h := range horizonMatrixWindows {
		for _, s := range horizonMatrixWindows {
			p := horizonMatrixPooled{HorizonHours: h, SellWindowHours: s}
			for _, c := range summary.Cells {
				if c.HorizonHours == h && c.SellWindowHours == s {
					p.Total += c.Total
					p.SlotHours += c.SlotHours
				}
			}
			if p.SlotHours > 0 {
				p.GPPerSlotH = p.Total / p.SlotHours
			}
			summary.Pooled = append(summary.Pooled, p)
		}
	}
	return summary
}

func renderHorizonMatrixSummary(summary horizonMatrixSummary) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("# Independent buy/sell horizon matrix")
	w("")
	w("commit `%s`; universe `%s`; source `db`; top-n %d; workers %d", summary.Commit, summary.Universe, summary.TopN, summary.Workers)
	w("database coverage `%d..%d`: %d/%d windows (%.4f%%)", summary.Coverage.FirstTS, summary.Coverage.LastTS,
		summary.Coverage.WindowCount, summary.Coverage.ExpectedWindowCount, 100*summary.Coverage.Coverage)
	w("pooled rates are `sum(P&L) / sum(realized slot-hours)`; cycle counts are recorded but never pooled as sample sizes")
	w("")

	for _, span := range summary.Spans {
		cells := matrixCellsForSpan(summary.Cells, span.Name)
		w("## %s", span.Name)
		w("")
		w("requested timestamps: start `%d`, last decision `%d`, common end `%d`", span.StartTS, span.LastDecisionTS, span.EndTS)
		if len(cells) > 0 {
			c := cells[0]
			if c.AdmissionSHA256 != "" {
				w("admission: epochs `%d..%d` (%d), items %d..%d, union %d, SHA-256 `%s`",
					c.AdmissionFirst, c.AdmissionLast, c.AdmissionEpochs, c.AdmissionMinItems,
					c.AdmissionMaxItems, c.UniverseSize, c.AdmissionSHA256)
			} else {
				// Not one panel selected once over the whole span: the
				// universe is re-ranked every hour over that hour's trailing
				// 24h, and it is IDENTICAL across arms (same hourly epochs,
				// same order), which is what the SHA-256 states.
				w("top-volume universe: hourly top-%d by trailing volume, union %d items, SHA-256 `%s`",
					summary.TopN, c.UniverseSize, c.UniverseSHA256)
			}
		}
		w("")
		renderRateMatrix(&b, cells, func(c horizonMatrixCellSummary) float64 { return c.GPPerSlotH })
		w("")
		w("Cycle counts (record only; decision steps differ with H):")
		w("")
		renderIntegerMatrix(&b, cells, func(c horizonMatrixCellSummary) int { return c.Cycles })
		w("")
		renderCellRanking(&b, cells, "Complete ranking")
		w("")
		renderMarginals(&b, cells)
		w("")
	}

	w("## Pooled")
	w("")
	pooledCells := pooledAsCells(summary.Pooled)
	renderRateMatrix(&b, pooledCells, func(c horizonMatrixCellSummary) float64 { return c.GPPerSlotH })
	w("")
	renderCellRanking(&b, pooledCells, "Complete pooled ranking")
	w("")
	renderMarginals(&b, pooledCells)
	w("")
	renderLeadingDiagnostics(&b, summary)
	return b.String()
}

func matrixCellsForSpan(cells []horizonMatrixCellSummary, span string) []horizonMatrixCellSummary {
	out := make([]horizonMatrixCellSummary, 0, 36)
	for _, c := range cells {
		if c.Span == span {
			out = append(out, c)
		}
	}
	return out
}

func pooledAsCells(pooled []horizonMatrixPooled) []horizonMatrixCellSummary {
	out := make([]horizonMatrixCellSummary, len(pooled))
	for i, p := range pooled {
		out[i] = horizonMatrixCellSummary{
			Span: "pooled", HorizonHours: p.HorizonHours, SellWindowHours: p.SellWindowHours,
			Total: p.Total, SlotHours: p.SlotHours, GPPerSlotH: p.GPPerSlotH,
		}
	}
	return out
}

func matrixCell(cells []horizonMatrixCellSummary, h, s float64) horizonMatrixCellSummary {
	for _, c := range cells {
		if c.HorizonHours == h && c.SellWindowHours == s {
			return c
		}
	}
	panic(fmt.Sprintf("missing matrix cell H=%g S=%g", h, s))
}

func renderRateMatrix(b *strings.Builder, cells []horizonMatrixCellSummary, value func(horizonMatrixCellSummary) float64) {
	fmt.Fprintln(b, "gp/slot-hr (buy H rows, sell S columns):")
	fmt.Fprintln(b)
	fmt.Fprint(b, "| H \\ S |")
	for _, s := range horizonMatrixWindows {
		fmt.Fprintf(b, " %g |", s)
	}
	fmt.Fprintln(b)
	fmt.Fprint(b, "|---:|")
	for range horizonMatrixWindows {
		fmt.Fprint(b, "---:|")
	}
	fmt.Fprintln(b)
	for _, h := range horizonMatrixWindows {
		fmt.Fprintf(b, "| %g |", h)
		for _, s := range horizonMatrixWindows {
			fmt.Fprintf(b, " %.1f |", value(matrixCell(cells, h, s)))
		}
		fmt.Fprintln(b)
	}
}

func renderIntegerMatrix(b *strings.Builder, cells []horizonMatrixCellSummary, value func(horizonMatrixCellSummary) int) {
	fmt.Fprint(b, "| H \\ S |")
	for _, s := range horizonMatrixWindows {
		fmt.Fprintf(b, " %g |", s)
	}
	fmt.Fprintln(b)
	fmt.Fprint(b, "|---:|")
	for range horizonMatrixWindows {
		fmt.Fprint(b, "---:|")
	}
	fmt.Fprintln(b)
	for _, h := range horizonMatrixWindows {
		fmt.Fprintf(b, "| %g |", h)
		for _, s := range horizonMatrixWindows {
			fmt.Fprintf(b, " %d |", value(matrixCell(cells, h, s)))
		}
		fmt.Fprintln(b)
	}
}

func rankMatrixCells(cells []horizonMatrixCellSummary) []horizonMatrixCellSummary {
	ranked := append([]horizonMatrixCellSummary(nil), cells...)
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].GPPerSlotH == ranked[j].GPPerSlotH {
			if ranked[i].HorizonHours == ranked[j].HorizonHours {
				return ranked[i].SellWindowHours < ranked[j].SellWindowHours
			}
			return ranked[i].HorizonHours < ranked[j].HorizonHours
		}
		return ranked[i].GPPerSlotH > ranked[j].GPPerSlotH
	})
	return ranked
}

func renderCellRanking(b *strings.Builder, cells []horizonMatrixCellSummary, title string) {
	fmt.Fprintf(b, "### %s\n\n", title)
	fmt.Fprintln(b, "| rank | H | S | diagonal | gp/slot-hr | P&L | slot-h | drawdown | cycles |")
	fmt.Fprintln(b, "|---:|---:|---:|:---:|---:|---:|---:|---:|---:|")
	for i, c := range rankMatrixCells(cells) {
		diagonal := ""
		if c.HorizonHours == c.SellWindowHours {
			diagonal = "yes"
		}
		fmt.Fprintf(b, "| %d | %g | %g | %s | %.1f | %.0f | %.1f | %.0f | %d |\n",
			i+1, c.HorizonHours, c.SellWindowHours, diagonal, c.GPPerSlotH,
			c.Total, c.SlotHours, c.MaxDrawdown, c.Cycles)
	}
}

func renderMarginals(b *strings.Builder, cells []horizonMatrixCellSummary) {
	fmt.Fprintln(b, "### Consecutive marginal effects")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "Increase buy H while holding sell S fixed (delta gp/slot-hr):")
	fmt.Fprintln(b)
	fmt.Fprint(b, "| H step \\ S |")
	for _, s := range horizonMatrixWindows {
		fmt.Fprintf(b, " %g |", s)
	}
	fmt.Fprintln(b)
	fmt.Fprint(b, "|:---|")
	for range horizonMatrixWindows {
		fmt.Fprint(b, "---:|")
	}
	fmt.Fprintln(b)
	for i := 1; i < len(horizonMatrixWindows); i++ {
		lo, hi := horizonMatrixWindows[i-1], horizonMatrixWindows[i]
		fmt.Fprintf(b, "| %g→%g |", lo, hi)
		for _, s := range horizonMatrixWindows {
			delta := matrixCell(cells, hi, s).GPPerSlotH - matrixCell(cells, lo, s).GPPerSlotH
			fmt.Fprintf(b, " %+.1f |", delta)
		}
		fmt.Fprintln(b)
	}
	fmt.Fprintln(b)
	fmt.Fprintln(b, "Increase sell S while holding buy H fixed (delta gp/slot-hr):")
	fmt.Fprintln(b)
	fmt.Fprint(b, "| H \\ S step |")
	for i := 1; i < len(horizonMatrixWindows); i++ {
		fmt.Fprintf(b, " %g→%g |", horizonMatrixWindows[i-1], horizonMatrixWindows[i])
	}
	fmt.Fprintln(b)
	fmt.Fprint(b, "|---:|")
	for i := 1; i < len(horizonMatrixWindows); i++ {
		fmt.Fprint(b, "---:|")
	}
	fmt.Fprintln(b)
	for _, h := range horizonMatrixWindows {
		fmt.Fprintf(b, "| %g |", h)
		for i := 1; i < len(horizonMatrixWindows); i++ {
			lo, hi := horizonMatrixWindows[i-1], horizonMatrixWindows[i]
			delta := matrixCell(cells, h, hi).GPPerSlotH - matrixCell(cells, h, lo).GPPerSlotH
			fmt.Fprintf(b, " %+.1f |", delta)
		}
		fmt.Fprintln(b)
	}
}

func renderLeadingDiagnostics(b *strings.Builder, summary horizonMatrixSummary) {
	fmt.Fprintln(b, "### Leading-cell diagnostics")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "| pooled rank | H | S | pooled gp/slot-hr | span | gp/slot-hr | buy touch | buy frac | sell touch | sell frac | drawdown | slot-h |")
	fmt.Fprintln(b, "|---:|---:|---:|---:|:---|---:|---:|---:|---:|---:|---:|---:|")
	ranked := rankMatrixCells(pooledAsCells(summary.Pooled))
	limit := 10
	if len(ranked) < limit {
		limit = len(ranked)
	}
	for i, p := range ranked[:limit] {
		for j, span := range summary.Spans {
			c := matrixCell(matrixCellsForSpan(summary.Cells, span.Name), p.HorizonHours, p.SellWindowHours)
			rank := ""
			pooledRate := ""
			if j == 0 {
				rank = strconv.Itoa(i + 1)
				pooledRate = fmt.Sprintf("%.1f", p.GPPerSlotH)
			}
			fmt.Fprintf(b, "| %s | %g | %g | %s | %s | %.1f | %.3f | %.3f | %.3f | %.3f | %.0f | %.1f |\n",
				rank, p.HorizonHours, p.SellWindowHours, pooledRate, span.Name, c.GPPerSlotH,
				c.RealBuyTouch, c.MeanBuyFrac, c.RealSellTouch, c.MeanSellFrac, c.MaxDrawdown, c.SlotHours)
		}
	}
}

func matrixFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func marshalJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func writeJSONAtomic(path string, v any) error {
	b, err := marshalJSON(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b)
}

func writeFileAtomic(path string, contents []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".horizon-matrix-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(contents); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
