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
	return compare(ctx, cfg, m, export, &comparisonCheckpoint{dir: dir, progress: progress})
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
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(binary)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		return err
	}
	// The report's mapping pin sorts by ID. Admission ties can depend on
	// the incoming order, so checkpoint compatibility also pins the exact
	// sequence that every replay in this comparison uses.
	orderedMapping, err := json.Marshal(mapping)
	if err != nil {
		return err
	}
	header := checkpointHeader{
		Version: checkpointVersion, BinarySHA256: hex.EncodeToString(h.Sum(nil)),
		OrderedMappingSHA256: checkpointHash(orderedMapping), Manifest: m, Export: export,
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

// run uses a completed replay only after its identity and checksum have
// been verified. Incomplete temporary files are invisible to readers.
func (c *comparisonCheckpoint) run(ctx context.Context, u checkpointUnit, arm compareArm, terms armTerms, export bool) (*Result, error) {
	replay := func() (*Result, error) {
		if u.Exclude != 0 {
			return arm.run(ctx, u.Replay, terms, export, u.Exclude)
		}
		return arm.run(ctx, u.Replay, terms, export)
	}
	if c == nil {
		return replay()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(c.dir, checkpointHash(key)+".json")
	raw, err := os.ReadFile(path)
	if err == nil {
		var record checkpointRecord
		var data checkpointResult
		if json.Unmarshal(raw, &record) != nil || checkpointHash(record.Data) != record.SHA256 ||
			json.Unmarshal(record.Data, &data) != nil || data.Identity != c.identity || data.Unit != u ||
			data.Result == nil || data.Result.UniverseSHA256 == nil || data.Result.Personal == nil {
			return nil, fmt.Errorf("checkpoint: corrupt or mismatched completed unit %s in %s; use a new directory", u, path)
		}
		c.report("reused", u)
		return data.Result, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("checkpoint: read %s: %w", u, err)
	}
	res, err := replay()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(checkpointResult{Identity: c.identity, Unit: u, Result: res})
	if err != nil {
		return nil, fmt.Errorf("checkpoint: encode %s: %w", u, err)
	}
	raw, err = json.Marshal(checkpointRecord{SHA256: checkpointHash(data), Data: data})
	if err != nil {
		return nil, err
	}
	if err := writeCheckpointFile(path, raw); err != nil {
		return nil, fmt.Errorf("checkpoint: save %s: %w", u, err)
	}
	c.report("saved", u)
	return res, nil
}

func (c *comparisonCheckpoint) report(action string, u checkpointUnit) {
	if c.progress != nil {
		fmt.Fprintf(c.progress, "checkpoint: %s %s\n", action, u)
	}
}

func checkpointHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Commit a complete file by renaming a synced sibling, then sync the
// directory entry. A process killed mid-write leaves only a temporary file.
func writeCheckpointFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".partial-*")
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
