package backtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// Cross-comparison reuse of arm replays.
//
// An arm replay's result depends only on the arm and the terms it runs
// under, never on the arm it is paired with, so a control shared by two
// comparisons need run once. A reuse store keys each completed replay by
// every effective input (armReuseInputs): the build and data pins, the
// ordered mapping, the replay kind and admission cut, the arm's profile,
// the resolved clock, execution and starting resources, any temporal
// block's boundaries and embargo, the excluded items and whether export
// evidence was produced. Arm names, roles, seeds and the other arm are not
// inputs. A reused replay is checked exactly as a fresh one: the manifest's
// pins before any replay, and pairing and admission afterwards. Pair-level
// figures -- differences, concentration selection and bootstrap intervals
// -- are always recomputed from the replays.

const reuseVersion = 1

// reuseMarker identifies a directory as a reuse store, so an unrelated or
// checkpoint directory is never filled with arm replays.
const reuseMarker = "reuse.json"

// DurableStorage names a comparison's optional durable directories:
// CheckpointDir resumes this comparison, ReuseDir shares verified arm
// replays across comparisons. Progress receives one line per replay saved
// or reused and, with ReuseDir, a closing reuse summary with its timing.
type DurableStorage struct {
	CheckpointDir string
	ReuseDir      string
	Progress      io.Writer
}

// CompareDurable is Compare, or CompareExporting when export is set, that
// saves completed arm replays to the directories storage names and uses
// those already saved there.
func CompareDurable(ctx context.Context, cfg *config.Config, m Manifest, export bool, storage DurableStorage) (*Comparison, []ArmExport, error) {
	r := &armReplays{started: time.Now()}
	if storage.CheckpointDir != "" {
		r.checkpoint = &comparisonCheckpoint{dir: storage.CheckpointDir, progress: storage.Progress}
	}
	if storage.ReuseDir != "" {
		r.reuse = &reuseStore{dir: storage.ReuseDir, progress: storage.Progress}
	}
	return compare(ctx, cfg, m, export, r)
}

// armReplays runs a comparison's arm replays, through its checkpoint and
// reuse store when it has them. A nil *armReplays replays every arm.
type armReplays struct {
	checkpoint *comparisonCheckpoint
	reuse      *reuseStore
	started    time.Time
}

func (r *armReplays) durable() bool {
	return r != nil && (r.checkpoint != nil || r.reuse != nil)
}

// replayBlock is a temporal block's identity as an arm replay input.
type replayBlock struct {
	StartTS        int64         `json:"start_ts"`
	EndTS          int64         `json:"end_ts"`
	EmbargoSeconds int64         `json:"embargo_seconds"`
	StateProtocol  StateProtocol `json:"state_protocol"`
}

// run replays u, or returns its verified result from the checkpoint or the
// reuse store. block is the temporal block u replays, nil for a scenario.
func (r *armReplays) run(ctx context.Context, u checkpointUnit, arm compareArm, terms armTerms, export bool, block *replayBlock) (*Result, error) {
	var exclude []int64
	if u.Exclude != 0 {
		exclude = []int64{u.Exclude}
	}
	if r == nil {
		return arm.run(ctx, u.Replay, terms, export, exclude...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var key reuseKey
	if r.reuse != nil {
		var err error
		if key, err = r.reuse.key(u.Replay, arm, terms, export, block, exclude); err != nil {
			return nil, err
		}
	}
	if r.checkpoint != nil {
		res, err := r.checkpoint.load(u, export, terms)
		if err != nil || res != nil {
			if err != nil || r.reuse == nil {
				return res, err
			}
			r.reuse.restored++
			if r.reuse.load(u, key, export, terms) == nil {
				if err := r.reuse.save(u, key, res); err != nil {
					return nil, err
				}
			}
			return res, err
		}
	}
	var res *Result
	if r.reuse != nil {
		res = r.reuse.load(u, key, export, terms)
		if res != nil {
			r.reuse.hits++
			r.reuse.report("hit %s %s", u, filepath.Base(key.path))
		}
	}
	if res == nil {
		started := time.Now()
		var err error
		if res, err = arm.run(ctx, u.Replay, terms, export, exclude...); err != nil {
			return nil, err
		}
		if r.reuse != nil {
			r.reuse.computed++
			r.reuse.replayTime += time.Since(started)
			if err := r.reuse.save(u, key, res); err != nil {
				return nil, err
			}
		}
	}
	if r.checkpoint != nil {
		if err := r.checkpoint.save(u, res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// finish reports the reuse summary once the comparison is complete.
func (r *armReplays) finish() {
	if r == nil || r.reuse == nil || r.reuse.progress == nil {
		return
	}
	s := r.reuse
	fmt.Fprintf(s.progress, "reuse: %d arm replays reused, %d computed, %d from checkpoint; replay time %s, elapsed %s\n",
		s.hits, s.computed, s.restored, s.replayTime.Round(time.Millisecond), time.Since(r.started).Round(time.Millisecond))
}

// armReuseInputs is every effective input of one arm replay. Its JSON is
// the replay's reuse key and is stored beside the result for inspection.
type armReuseInputs struct {
	Version              int                    `json:"version"`
	BinarySHA256         string                 `json:"binary_sha256"`
	CodeVersion          string                 `json:"code_version"`
	Contracts            *Contracts             `json:"contracts"`
	SchemaSHA256         string                 `json:"schema_sha256"`
	Input                *store.Digest          `json:"input"`
	Mapping              *MappingIdentity       `json:"mapping"`
	OrderedMappingSHA256 string                 `json:"ordered_mapping_sha256"`
	TaxRules             *taxes.RuleSet         `json:"tax_rules"`
	Prediction           *PredictionAssumptions `json:"prediction"`
	Replay               ReplayKind             `json:"replay"`
	TopN                 int                    `json:"top_n"`
	Profile              Profile                `json:"profile"`
	Decisions            []int64                `json:"decisions"`
	CutoffTS             int64                  `json:"cutoff_ts"`
	Execution            ManifestExecution      `json:"execution"`
	Personal             PersonalContext        `json:"personal_context"`
	Block                *replayBlock           `json:"block,omitempty"`
	ExcludeItemIDs       []int64                `json:"exclude_item_ids,omitempty"`
	Export               bool                   `json:"export"`
}

type reuseKey struct {
	inputs json.RawMessage
	path   string
}

type reuseStore struct {
	dir      string
	progress io.Writer
	// base holds the comparison-wide inputs every key starts from.
	base       armReuseInputs
	hits       int
	computed   int
	restored   int
	replayTime time.Duration
}

type reuseMarkerFile struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
}

type reuseRecord struct {
	Inputs json.RawMessage `json:"inputs"`
	Result *Result         `json:"result"`
}

// open records the comparison-wide inputs and prepares the directory,
// refusing a nonempty one that is not a reuse store of this version.
func (s *reuseStore) open(pins *Pins, mapping []evaluate.MappingItem) error {
	binary, err := executableSHA256()
	if err != nil {
		return err
	}
	ordered, err := orderedMappingSHA256(mapping)
	if err != nil {
		return err
	}
	s.base = armReuseInputs{Version: reuseVersion, BinarySHA256: binary, CodeVersion: pins.CodeVersion,
		Contracts: pins.Contracts, SchemaSHA256: pins.SchemaSHA256, Input: pins.Input, Mapping: pins.Mapping,
		OrderedMappingSHA256: ordered, TaxRules: pins.TaxRules, Prediction: pins.Prediction}

	want, err := json.Marshal(reuseMarkerFile{Format: "flip backtest compare arm replays", Version: reuseVersion})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	// Serialize only marker initialization. Lock the directory itself so
	// there is no lock file in a refused directory or after interruption.
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := filepath.Join(s.dir, reuseMarker)
	got, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			// A killed initializer may leave its own temporary marker.
			if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), ".partial-"+reuseMarker+"-") {
				return fmt.Errorf("%s missing in nonempty directory %s; use a new directory", reuseMarker, s.dir)
			}
		}
		return writeCheckpointFile(path, want)
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s in %s is from another format version or corrupt; use a new directory", reuseMarker, s.dir)
	}
	return nil
}

func (s *reuseStore) key(kind ReplayKind, arm compareArm, terms armTerms, export bool, block *replayBlock, exclude []int64) (reuseKey, error) {
	in := s.base
	in.Replay, in.TopN, in.Profile = kind, arm.topN, arm.profile
	in.Decisions, in.CutoffTS, in.Execution, in.Personal = terms.decisions, terms.cutoff, terms.execution, *terms.personal
	in.Block, in.ExcludeItemIDs, in.Export = block, exclude, export
	raw, err := json.Marshal(in)
	if err != nil {
		return reuseKey{}, err
	}
	return reuseKey{inputs: raw, path: filepath.Join(s.dir, checkpointHash(raw)+".json")}, nil
}

// load returns the stored replay for key, or nil on a miss. An artifact
// that is incomplete, corrupt, keyed by other inputs or lacking the export
// evidence key requires is a miss and is replaced when the replay is saved.
// An exported replay has one decision record for each resolved clock instant
// and one conservation point after each decision plus the accounting boundary.
func (s *reuseStore) load(u checkpointUnit, key reuseKey, export bool, terms armTerms) *Result {
	raw, err := os.ReadFile(key.path)
	if errors.Is(err, os.ErrNotExist) {
		s.report("miss %s (no artifact)", u)
		return nil
	}
	reason := ""
	var record checkpointRecord
	var data reuseRecord
	switch {
	case err != nil:
		reason = err.Error()
	case json.Unmarshal(raw, &record) != nil || checkpointHash(record.Data) != record.SHA256 ||
		json.Unmarshal(record.Data, &data) != nil:
		reason = "incomplete or corrupt artifact"
	case !bytes.Equal(data.Inputs, key.inputs):
		reason = "artifact inputs differ"
	default:
		reason = replayResultIssue(data.Result, export, terms)
	}
	if reason != "" {
		s.report("miss %s (%s)", u, reason)
		return nil
	}
	return data.Result
}

// Check checkpoint results and stored artifacts against the same evidence
// requirements before sharing them across comparisons.
func replayResultIssue(res *Result, export bool, terms armTerms) string {
	if res == nil || res.UniverseSHA256 == nil || res.Personal == nil {
		return "incomplete artifact"
	}
	if res.Clock.Mode != ClockSchedule || !slices.Equal(res.Clock.Decisions, terms.decisions) || res.Clock.CutoffTS != terms.cutoff ||
		res.Clock.SHA256 != clockSHA256(terms.decisions, terms.cutoff) {
		return "artifact clock differs"
	}
	if len(personalDiff(*res.Personal, *terms.personal)) > 0 || len(executionDiff(resultTerms(res, terms.execution).execution, terms.execution)) > 0 {
		return "artifact replay terms differ"
	}
	if !export {
		if len(res.Conservation) > 0 || len(res.Decisions) > 0 {
			return "artifact export evidence differs"
		}
		return ""
	}
	if len(res.Decisions) != len(terms.decisions) || len(res.Conservation) != len(terms.decisions)+1 {
		return "incomplete export evidence"
	}
	for i, ts := range terms.decisions {
		if res.Decisions[i].TS != ts || res.Conservation[i].TS != ts || res.Conservation[i].Kind != pointDecision {
			return "artifact export evidence differs"
		}
	}
	boundary := res.Conservation[len(terms.decisions)]
	if boundary.TS != terms.cutoff || boundary.Kind != pointBoundary {
		return "artifact export evidence differs"
	}
	return ""
}

func (s *reuseStore) save(u checkpointUnit, key reuseKey, res *Result) error {
	data, err := json.Marshal(reuseRecord{Inputs: key.inputs, Result: res})
	if err != nil {
		return fmt.Errorf("reuse: encode %s: %w", u, err)
	}
	raw, err := json.Marshal(checkpointRecord{SHA256: checkpointHash(data), Data: data})
	if err != nil {
		return err
	}
	if err := writeCheckpointFile(key.path, raw); err != nil {
		return fmt.Errorf("reuse: save %s: %w", u, err)
	}
	s.report("saved %s %s", u, filepath.Base(key.path))
	return nil
}

func (s *reuseStore) report(format string, u checkpointUnit, args ...any) {
	if s.progress != nil {
		fmt.Fprintf(s.progress, "reuse: "+format+"\n", append([]any{u}, args...)...)
	}
}
