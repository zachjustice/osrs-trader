package backtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

const checkpointVersion = 1

// CompareCheckpointing resumes a comparison from completed arm replays in
// dir. The same resolved manifest, input pins, binary and export mode are
// required. Progress is reported only after a result is committed.
func CompareCheckpointing(ctx context.Context, cfg *config.Config, m Manifest, export bool, dir string, progress io.Writer) (*Comparison, []ArmExport, error) {
	return CompareDurable(ctx, cfg, m, export, DurableStorage{CheckpointDir: dir, Progress: progress})
}

type comparisonCheckpoint struct {
	dir      string
	progress io.Writer
	identity string
	lock     *os.File
}

type checkpointHeader struct {
	Version              int      `json:"version"`
	BinarySHA256         string   `json:"binary_sha256"`
	OrderedMappingSHA256 string   `json:"ordered_mapping_sha256"`
	Manifest             Manifest `json:"manifest"`
	Export               bool     `json:"export"`
}

func (c *comparisonCheckpoint) open(m Manifest, export bool, mapping []evaluate.MappingItem) error {
	binary, err := executableSHA256()
	if err != nil {
		return err
	}
	orderedMapping, err := orderedMappingSHA256(mapping)
	if err != nil {
		return err
	}
	header := checkpointHeader{
		Version: checkpointVersion, BinarySHA256: binary,
		OrderedMappingSHA256: orderedMapping, Manifest: m, Export: export,
	}
	raw, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return fmt.Errorf("cannot lock checkpoint directory (another comparison may be running): %w", err)
	}
	c.lock = lock
	path := filepath.Join(c.dir, "checkpoint.json")
	got, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(c.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Name() != ".lock" {
				return fmt.Errorf("checkpoint header missing in nonempty directory %s; use a new directory", c.dir)
			}
		}
		if err := writeCheckpointFile(path, raw); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		var previous checkpointHeader
		if err := json.Unmarshal(got, &previous); err != nil {
			return fmt.Errorf("corrupt checkpoint header: %w", err)
		}
		switch {
		case previous.Version != header.Version:
			return fmt.Errorf("checkpoint format version %d is incompatible with %d; use a new directory", previous.Version, header.Version)
		case previous.BinarySHA256 != header.BinarySHA256:
			return fmt.Errorf("checkpoint build identity mismatch; use the original binary or a new directory")
		case previous.Export != header.Export:
			return fmt.Errorf("checkpoint export mode mismatch; use the original export mode or a new directory")
		case previous.OrderedMappingSHA256 != header.OrderedMappingSHA256:
			return fmt.Errorf("checkpoint input pins mismatch: ordered mapping changed; use the original mapping or a new directory")
		case !bytes.Equal(got, raw):
			return fmt.Errorf("checkpoint resolved manifest or input pins mismatch (or corrupt header); use the original inputs or a new directory")
		}
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".partial-") && c.progress != nil {
			fmt.Fprintf(c.progress, "checkpoint: ignoring incomplete temporary file %q; unfinished replay will run again\n", entry.Name())
		}
	}
	c.identity = checkpointHash(raw)
	return nil
}

func (c *comparisonCheckpoint) close() {
	if c != nil && c.lock != nil {
		// Closing also releases the advisory lock after an interruption.
		c.lock.Close()
	}
}

type checkpointUnit struct {
	Replay  ReplayKind
	Phase   string
	Name    string
	Arm     string
	Exclude int64
}

func (u checkpointUnit) String() string {
	s := fmt.Sprintf("%s %s %q %s", u.Replay, u.Phase, u.Name, u.Arm)
	if u.Exclude != 0 {
		s += fmt.Sprintf(" (exclude %d)", u.Exclude)
	}
	return s
}

type checkpointResult struct {
	Identity string
	Unit     checkpointUnit
	Result   *Result
}

type checkpointRecord struct {
	SHA256 string          `json:"sha256"`
	Data   json.RawMessage `json:"data"`
}

// load returns a completed replay only after its identity and checksum
// have been verified, or nil when u has not completed. Incomplete
// temporary files are invisible to readers.
func (c *comparisonCheckpoint) load(u checkpointUnit, export bool, terms armTerms) (*Result, error) {
	path, err := c.path(u)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checkpoint: read %s: %w", u, err)
	}
	var record checkpointRecord
	var data checkpointResult
	if json.Unmarshal(raw, &record) != nil || checkpointHash(record.Data) != record.SHA256 ||
		json.Unmarshal(record.Data, &data) != nil || data.Identity != c.identity || data.Unit != u {
		return nil, fmt.Errorf("checkpoint: corrupt or mismatched completed unit %s in %s; use a new directory", u, path)
	}
	if reason := replayResultIssue(data.Result, export, terms); reason != "" {
		return nil, fmt.Errorf("checkpoint: corrupt or mismatched completed unit %s in %s: %s; use a new directory", u, path, reason)
	}
	c.report("reused", u)
	return data.Result, nil
}

func (c *comparisonCheckpoint) save(u checkpointUnit, res *Result) error {
	path, err := c.path(u)
	if err != nil {
		return err
	}
	data, err := json.Marshal(checkpointResult{Identity: c.identity, Unit: u, Result: res})
	if err != nil {
		return fmt.Errorf("checkpoint: encode %s: %w", u, err)
	}
	raw, err := json.Marshal(checkpointRecord{SHA256: checkpointHash(data), Data: data})
	if err != nil {
		return err
	}
	if err := writeCheckpointFile(path, raw); err != nil {
		return fmt.Errorf("checkpoint: save %s: %w", u, err)
	}
	c.report("saved", u)
	return nil
}

func (c *comparisonCheckpoint) path(u checkpointUnit) (string, error) {
	key, err := json.Marshal(u)
	if err != nil {
		return "", err
	}
	return filepath.Join(c.dir, checkpointHash(key)+".json"), nil
}

func (c *comparisonCheckpoint) report(action string, u checkpointUnit) {
	if c.progress != nil {
		fmt.Fprintf(c.progress, "checkpoint: %s %s\n", action, u)
	}
}

func executableSHA256() (string, error) {
	binary, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(binary)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// The report's mapping pin sorts by ID. Admission ties can depend on the
// incoming order, so durable replays also pin the exact sequence that
// every replay in a comparison uses.
func orderedMappingSHA256(mapping []evaluate.MappingItem) (string, error) {
	raw, err := json.Marshal(mapping)
	if err != nil {
		return "", err
	}
	return checkpointHash(raw), nil
}

func checkpointHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Commit a complete file by renaming a synced sibling, then sync the
// directory entry. A process killed mid-write leaves only a temporary file.
func writeCheckpointFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".partial-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
