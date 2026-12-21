package backtest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

// reuseLog is one comparison's reuse progress: each unit's outcome
// ("hit" or "miss", then "saved" for a computed unit) and miss reasons.
type reuseLog struct {
	outcome map[string]string
	reasons map[string]string
	summary string
}

func parseReuseLog(t *testing.T, progress string) reuseLog {
	t.Helper()
	l := reuseLog{outcome: map[string]string{}, reasons: map[string]string{}}
	for _, line := range strings.Split(strings.TrimSpace(progress), "\n") {
		rest, ok := strings.CutPrefix(line, "reuse: ")
		if !ok {
			continue
		}
		action, unit, _ := strings.Cut(rest, " ")
		switch action {
		case "hit", "saved":
			// Strip the trailing artifact file name.
			unit = unit[:strings.LastIndex(unit, " ")]
		case "miss":
			reason := unit[strings.LastIndex(unit, " (")+2 : len(unit)-1]
			unit = unit[:strings.LastIndex(unit, " (")]
			l.reasons[unit] = reason
		default:
			l.summary = line
			continue
		}
		if action == "saved" && l.outcome[unit] != "miss" {
			t.Fatalf("unit %s saved without a reported miss:\n%s", unit, progress)
		}
		l.outcome[unit] = action
	}
	return l
}

func (l reuseLog) count(action string) int {
	n := 0
	for _, a := range l.outcome {
		if a == action {
			n++
		}
	}
	return n
}

func compareReusing(t *testing.T, cfg *config.Config, m Manifest, export bool, dir string) (*Comparison, []ArmExport, reuseLog) {
	t.Helper()
	var progress bytes.Buffer
	c, exports, err := CompareDurable(context.Background(), cfg, m, export, DurableStorage{ReuseDir: dir, Progress: &progress})
	if err != nil {
		t.Fatalf("CompareDurable: %v\n%s", err, &progress)
	}
	return c, exports, parseReuseLog(t, progress.String())
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A second comparison sharing the first's control replays only its
// variant, and its report and exports are those of a run with no store:
// the differences, the concentration selection and the bootstrap drawn
// from its own seed are recomputed from the replays.
func TestCompareReusesSharedControlAcrossManifests(t *testing.T) {
	path := seedClockStoreHours(t, 48, nil)
	serveClockMapping(t)
	cfg := testCfg(t, path)
	cfg.MinProfitPerSlot = 100
	cfg.MinNetMargin = 0
	first := mustParseManifest(t, temporalManifestJSON("", ""))
	second := mustParseManifest(t, strings.NewReplacer(`"seed": 546`, `"seed": 9001`,
		`"name": "control"`, `"name": "shared"`, `"name": "relative-touch"`, `"name": "wide-grid"`,
		`"experiment": "relative-touch"`, `"experiment": "wide-grid"`).Replace(temporalManifestJSON("", "")))

	cleanFirst, _, err := CompareExporting(context.Background(), cfg, first)
	if err != nil {
		t.Fatal(err)
	}
	clean, cleanExports, err := CompareExporting(context.Background(), cfg, second)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	_, _, cold := compareReusing(t, cfg, first, true, dir)
	if cold.count("hit") != 0 || cold.count("saved") == 0 {
		t.Fatalf("empty store reported hits: %+v", cold)
	}
	warm, warmExports, log := compareReusing(t, cfg, second, true, dir)
	if got, want := mustJSON(t, warm), mustJSON(t, clean); !bytes.Equal(got, want) {
		t.Fatalf("warm report differs from a clean run:\n%s\nwant %s", got, want)
	}
	if got, want := mustJSON(t, warmExports), mustJSON(t, cleanExports); !bytes.Equal(got, want) {
		t.Fatal("warm exports differ from a clean run")
	}

	// Concentration replays exclude the role's top item, which depends on
	// the pair; the control's exclusion replay is shared only when both
	// comparisons selected the same item. The fixture selects the same
	// held-out item and different development items.
	shared := map[string]bool{}
	for i, s := range clean.Temporal.Replays[0].Summaries {
		before := cleanFirst.Temporal.Replays[0].Summaries[i].Concentration.TopItemID
		shared[string(s.Role)] = s.Concentration.TopItemID == before
		if s.Concentration.Without == nil || before == 0 {
			t.Fatalf("fixture must exercise %s concentration replays in both comparisons", s.Role)
		}
	}
	if !shared["held-out"] || shared["development"] {
		t.Fatalf("fixture must share only the held-out top item, got %v", shared)
	}
	for unit, outcome := range log.outcome {
		name, rest, _ := strings.Cut(unit[strings.Index(unit, `"`)+1:], `"`)
		want := "saved"
		if strings.HasPrefix(rest, " control") {
			want = "hit"
			if strings.Contains(unit, " exclusion ") && !(name == "held-out" && shared["held-out"]) {
				want = "saved"
			}
		}
		if outcome != want {
			t.Errorf("unit %s: %s, want %s", unit, outcome, want)
		}
	}
	if !strings.Contains(log.summary, "reused") || !strings.Contains(log.summary, "elapsed") {
		t.Errorf("no reuse summary with timing: %q", log.summary)
	}
}

// A completed checkpoint is also an eligible source for cross-comparison
// reuse. Resuming it with an empty reuse store publishes its verified arm
// results, so a later manifest with the same control can avoid replaying it.
func TestCompareCheckpointHitSeedsReuseStore(t *testing.T) {
	cfg := compareFixture(t)
	checkpoint := t.TempDir()
	reuse := t.TempDir()
	first := compareManifest(t)

	if _, _, err := CompareDurable(context.Background(), cfg, first, false, DurableStorage{CheckpointDir: checkpoint}); err != nil {
		t.Fatal(err)
	}
	var resumed bytes.Buffer
	if _, _, err := CompareDurable(context.Background(), cfg, first, false, DurableStorage{CheckpointDir: checkpoint, ReuseDir: reuse, Progress: &resumed}); err != nil {
		t.Fatal(err)
	}
	seeded := parseReuseLog(t, resumed.String())
	const summary = "0 arm replays reused, 0 computed, 4 from checkpoint"
	if !strings.Contains(seeded.summary, summary) {
		t.Errorf("empty store on resume: %s", seeded.summary)
	}
	var again bytes.Buffer
	if _, _, err := CompareDurable(context.Background(), cfg, first, false, DurableStorage{CheckpointDir: checkpoint, ReuseDir: reuse, Progress: &again}); err != nil {
		t.Fatal(err)
	}
	if log := parseReuseLog(t, again.String()); !strings.Contains(log.summary, summary) || log.count("hit") != 0 || log.count("saved") != 0 {
		t.Errorf("populated store on resume: %s", &again)
	}
	if seeded.count("saved") != 4 {
		t.Fatalf("checkpoint resume saved %d reuse artifacts, want 4:\n%s", seeded.count("saved"), &resumed)
	}

	second := compareManifest(t)
	second.Variant.Name, second.Variant.Experiment = "wide-grid", "wide-grid"
	_, _, log := compareReusing(t, cfg, second, false, reuse)
	for unit, outcome := range log.outcome {
		if strings.Contains(unit, " control") && outcome != "hit" {
			t.Errorf("shared control %s was %s, want hit", unit, outcome)
		}
	}
	if log.count("hit") != 2 {
		t.Fatalf("different manifest reused %d arms, want its two control replays: %+v", log.count("hit"), log)
	}
}

// Every effective input of an arm replay keys it: changing one replays
// the affected arms, and changing only labels or the seed replays none.
func TestCompareReuseMissesChangedInputs(t *testing.T) {
	cfg := compareFixture(t)
	base := compareManifest(t)
	dir := t.TempDir()
	_, _, cold := compareReusing(t, cfg, base, false, dir)
	units := cold.count("saved")
	if units != 4 {
		t.Fatalf("%d units saved, want both arms on both replays", units)
	}

	edit := func(f func(*Manifest)) Manifest {
		m := compareManifest(t)
		f(&m)
		return m
	}
	for _, tc := range []struct {
		name      string
		m         Manifest
		export    bool
		wantSaved []string
	}{
		{"labels and seed only", edit(func(m *Manifest) {
			m.Seed, m.Control.Name, m.Variant.Name = 1, "baseline", "touch"
		}), false, nil},
		{"starting resources", edit(func(m *Manifest) { m.Personal.Gold = 2_000_000 }), false,
			[]string{"db-prefilter control", "db-prefilter variant", "db-top-volume control", "db-top-volume variant"}},
		{"execution", edit(func(m *Manifest) { m.Execution.ReplayFillRate = 0.2 }), false,
			[]string{"db-prefilter control", "db-prefilter variant", "db-top-volume control", "db-top-volume variant"}},
		{"resolved clock", edit(func(m *Manifest) { m.Clock.Decisions = m.Clock.Decisions[:2] }), false,
			[]string{"db-prefilter control", "db-prefilter variant", "db-top-volume control", "db-top-volume variant"}},
		{"control strategy", edit(func(m *Manifest) { m.Control.Experiment = "wide-grid" }), false,
			[]string{"db-prefilter control", "db-top-volume control"}},
		{"control admission cut", edit(func(m *Manifest) { m.Treatment, m.Control.TopN = TreatmentAdmission, 2; m.Variant.Experiment = "" }), false,
			[]string{"db-prefilter control", "db-top-volume control"}},
		{"export evidence", base, true,
			[]string{"db-prefilter control", "db-prefilter variant", "db-top-volume control", "db-top-volume variant"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each case reads the base comparison's artifacts, not another
			// case's, so it uses a copy of the store.
			store := copyDir(t, dir)
			_, _, log := compareReusing(t, cfg, tc.m, tc.export, store)
			var saved []string
			for unit, outcome := range log.outcome {
				if outcome == "saved" {
					parts := strings.Fields(unit)
					saved = append(saved, parts[0]+" "+parts[len(parts)-1])
				}
			}
			slices.Sort(saved)
			if !slices.Equal(saved, tc.wantSaved) {
				t.Fatalf("replayed %v, want %v", saved, tc.wantSaved)
			}
			for unit, reason := range log.reasons {
				if reason != "no artifact" {
					t.Errorf("unit %s missed for %q, want no artifact under its inputs", unit, reason)
				}
			}
		})
	}

	// The build and data pins key every replay: a reordered mapping and
	// a changed market row each miss everywhere.
	files, err := filepath.Glob(filepath.Join(cfg.CacheDir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("mapping cache files = %v, %v", files, err)
	}
	original, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(original, &rows); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rows)
	if err := os.WriteFile(files[0], mustJSON(t, rows), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, log := compareReusing(t, cfg, base, false, copyDir(t, dir)); log.count("hit") != 0 {
		t.Errorf("reordered mapping reused %d replays", log.count("hit"))
	}
	if err := os.WriteFile(files[0], original, 0o600); err != nil {
		t.Fatal(err)
	}

	changed := testCfg(t, seedClockStoreHours(t, compareHours, func(r *clockRow) bool {
		if r.ts == clockBase && r.itemID == 1 {
			r.low++
		}
		return true
	}))
	changed.MinProfitPerSlot, changed.MinNetMargin = cfg.MinProfitPerSlot, cfg.MinNetMargin
	if _, _, log := compareReusing(t, changed, base, false, copyDir(t, dir)); log.count("hit") != 0 {
		t.Errorf("changed market row reused %d replays", log.count("hit"))
	}
}

// Temporal block identity, embargo, state protocol and exclusions key a
// replay apart from its scenario terms.
func TestArmReuseKeySeparatesBlocksAndExclusions(t *testing.T) {
	s := &reuseStore{dir: t.TempDir()}
	arm := compareArm{topN: 3}
	terms := armTerms{decisions: []int64{10, 20}, cutoff: 30, personal: PersonalContext{Gold: 1, Slots: 8}.normalized()}
	block := replayBlock{StartTS: 10, EndTS: 30, EmbargoSeconds: 5, StateProtocol: StateReset}
	key := func(b *replayBlock, exclude []int64) string {
		k, err := s.key(ReplayDBTopVolume, arm, terms, false, b, exclude)
		if err != nil {
			t.Fatal(err)
		}
		return k.path
	}
	withBlock := func(f func(*replayBlock)) *replayBlock {
		b := block
		f(&b)
		return &b
	}
	keys := map[string]string{
		"scenario":      key(nil, nil),
		"block":         key(&block, nil),
		"start":         key(withBlock(func(b *replayBlock) { b.StartTS = 5 }), nil),
		"end":           key(withBlock(func(b *replayBlock) { b.EndTS = 35 }), nil),
		"embargo":       key(withBlock(func(b *replayBlock) { b.EmbargoSeconds = 6 }), nil),
		"protocol":      key(withBlock(func(b *replayBlock) { b.StateProtocol = "carry" }), nil),
		"exclude 1":     key(&block, []int64{1}),
		"exclude 2":     key(&block, []int64{2}),
		"scenario excl": key(nil, []int64{1}),
	}
	seen := map[string]string{}
	for name, k := range keys {
		if other, ok := seen[k]; ok {
			t.Errorf("%s and %s share a reuse key", name, other)
		}
		seen[k] = name
	}
	if key(&block, []int64{2}) != keys["exclude 2"] {
		t.Error("the same inputs keyed two different artifacts")
	}
}

// An incomplete, corrupt or misfiled artifact is a miss that the replay
// replaces; it never stands in for a result.
func TestCompareReuseReplacesIncompleteArtifacts(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	_, want := mustCompare(t, cfg, m)
	dir := t.TempDir()
	compareReusing(t, cfg, m, false, dir)

	artifacts, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifacts = slices.DeleteFunc(artifacts, func(p string) bool { return filepath.Base(p) == reuseMarker })
	if len(artifacts) != 4 {
		t.Fatalf("%d artifacts, want 4", len(artifacts))
	}
	raw0, err := os.ReadFile(artifacts[0])
	if err != nil {
		t.Fatal(err)
	}
	raw1, err := os.ReadFile(artifacts[1])
	if err != nil {
		t.Fatal(err)
	}
	// A truncated write, then two valid artifacts filed under each
	// other's keys.
	if err := os.WriteFile(artifacts[0], raw1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifacts[1], raw0, 0o600); err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(artifacts[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifacts[2], raw2[:len(raw2)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	// A checksummed record whose result lacks its admission identity.
	var record checkpointRecord
	var data reuseRecord
	raw3, err := os.ReadFile(artifacts[3])
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(raw3, &record) != nil || json.Unmarshal(record.Data, &data) != nil {
		t.Fatal("artifact is not a reuse record")
	}
	data.Result.UniverseSHA256 = nil
	record.Data = mustJSON(t, data)
	record.SHA256 = checkpointHash(record.Data)
	if err := os.WriteFile(artifacts[3], mustJSON(t, record), 0o600); err != nil {
		t.Fatal(err)
	}

	c, _, log := compareReusing(t, cfg, m, false, dir)
	if got := mustJSON(t, c); !bytes.Equal(got, want) {
		t.Fatalf("report after damaged artifacts differs:\n%s\nwant %s", got, want)
	}
	reasons := slices.Collect(func(yield func(string) bool) {
		for _, r := range log.reasons {
			if !yield(r) {
				return
			}
		}
	})
	slices.Sort(reasons)
	if wantReasons := []string{"artifact inputs differ", "artifact inputs differ", "incomplete artifact", "incomplete or corrupt artifact"}; !slices.Equal(reasons, wantReasons) || log.count("saved") != 4 {
		t.Fatalf("misses %v, saved %d; want %v and all four replaced", reasons, log.count("saved"), wantReasons)
	}
	if _, _, again := compareReusing(t, cfg, m, false, dir); again.count("hit") != 4 {
		t.Fatalf("replaced artifacts not reused: %+v", again)
	}
}

// Checksummed artifacts still need the requested clock and complete export
// evidence, including the identity of every Decision.
func TestCompareReuseReplacesArtifactsWithIncompleteEvidence(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	_, wantExports, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compareReusing(t, cfg, m, true, dir)

	artifacts, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifacts = slices.DeleteFunc(artifacts, func(p string) bool { return filepath.Base(p) == reuseMarker })
	if len(artifacts) != 4 {
		t.Fatalf("%d artifacts, want 4", len(artifacts))
	}
	for i, damage := range []func(*Result){
		func(r *Result) { r.Decisions = nil },
		func(r *Result) { r.Clock = Clock{} },
		func(r *Result) { r.Decisions[1].TS = r.Decisions[0].TS },
	} {
		var record checkpointRecord
		var data reuseRecord
		raw, err := os.ReadFile(artifacts[i])
		if err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal(raw, &record) != nil || json.Unmarshal(record.Data, &data) != nil {
			t.Fatal("artifact is not a reuse record")
		}
		damage(data.Result)
		record.Data = mustJSON(t, data)
		record.SHA256 = checkpointHash(record.Data)
		if err := os.WriteFile(artifacts[i], mustJSON(t, record), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	_, exports, log := compareReusing(t, cfg, m, true, dir)
	if got, want := mustJSON(t, exports), mustJSON(t, wantExports); !bytes.Equal(got, want) {
		t.Fatal("exports after incomplete artifacts differ from a clean run")
	}
	if log.count("saved") != 3 || log.count("hit") != 1 {
		t.Fatalf("want three damaged replays recomputed and one hit: %+v", log)
	}

}

// A reuse hit is checked like a fresh replay: a stale input pin refuses
// the comparison before any reuse, and a stale admission pin refuses it
// after the reused replays report a different admission.
func TestCompareReuseKeepsPinAndAdmissionChecks(t *testing.T) {
	cfg := compareFixture(t)
	c, _ := mustCompare(t, cfg, compareManifest(t))
	dir := t.TempDir()
	compareReusing(t, cfg, c.Manifest, false, dir)

	pinned := func() Manifest {
		var m Manifest
		if err := json.Unmarshal(mustJSON(t, c.Manifest), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	stale := pinned()
	stale.Pins.Mapping.SHA256 = strings.Repeat("0", 64)
	var progress bytes.Buffer
	_, _, err := CompareDurable(context.Background(), cfg, stale, false, DurableStorage{ReuseDir: dir, Progress: &progress})
	if err == nil || !strings.Contains(err.Error(), "pin mismatch: mapping") || strings.Contains(progress.String(), "reuse: hit") {
		t.Fatalf("stale mapping pin: %v\n%s", err, &progress)
	}

	stale = pinned()
	stale.Pins.Admission[0].SHA256 = strings.Repeat("0", 64)
	progress.Reset()
	_, _, err = CompareDurable(context.Background(), cfg, stale, false, DurableStorage{ReuseDir: dir, Progress: &progress})
	if err == nil || !strings.Contains(err.Error(), "pin mismatch: admission") || !strings.Contains(progress.String(), "reuse: hit") {
		t.Fatalf("stale admission pin on reused replays: %v\n%s", err, &progress)
	}
}

// A valid checksum does not justify restoring a checkpoint missing its
// resolved clock. Unlike the reusable store, checkpoints refuse corruption.
func TestCompareCheckpointRefusesIncompleteClock(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	dir := t.TempDir()
	if _, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, nil); err != nil {
		t.Fatal(err)
	}
	unit := checkpointUnit{Replay: ReplayDBPrefilter, Phase: "scenario", Name: "declared", Arm: "control"}
	path, err := (&comparisonCheckpoint{dir: dir}).path(unit)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record checkpointRecord
	var data checkpointResult
	if json.Unmarshal(raw, &record) != nil || json.Unmarshal(record.Data, &data) != nil {
		t.Fatal("artifact is not a checkpoint record")
	}
	data.Result.Clock = Clock{}
	record.Data = mustJSON(t, data)
	record.SHA256 = checkpointHash(record.Data)
	if err := os.WriteFile(path, mustJSON(t, record), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, nil); err == nil || !strings.Contains(err.Error(), "artifact clock differs") {
		t.Fatalf("incomplete checkpoint should be refused, got %v", err)
	}
}

// A store is a dedicated directory: one with other files is refused.
func TestCompareReuseRefusesForeignDirectory(t *testing.T) {
	cfg := compareFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := CompareDurable(context.Background(), cfg, compareManifest(t), false, DurableStorage{ReuseDir: dir})
	if err == nil || !strings.Contains(err.Error(), "missing in nonempty directory") {
		t.Fatalf("foreign directory accepted: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("refused directory was written: %v", entries)
	}
}

// Initializing the same directory concurrently, including after a killed
// marker write, must leave a store every comparison can open.
func TestReuseStoreRecoversInterruptedInitialization(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".partial-"+reuseMarker+"-interrupted"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 4)
	for range 4 {
		go func() {
			<-start
			s := reuseStore{dir: dir}
			results <- s.open(&Pins{}, nil)
		}()
	}
	close(start)
	for range 4 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	cfg := compareFixture(t)
	m := compareManifest(t)
	_, _, log := compareReusing(t, cfg, m, false, dir)
	if log.count("saved") != 4 {
		t.Fatalf("initialized store could not save all four replays: %+v", log)
	}
}

func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}
