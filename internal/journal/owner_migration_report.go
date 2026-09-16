package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// OwnerMigrationReportVersion identifies the external conversion report's
// shape. It is a recovery artifact an operator (and a later diagnostic) reads
// long after the binary that wrote it is gone, so the format announces itself
// rather than being inferred from which fields happen to be present.
const OwnerMigrationReportVersion = "flip.owner-migration.report/1"

// The three durable states an attempt can be found in. They exist because the
// interesting failure is not "the conversion broke" -- that rolls back -- but
// "the process vanished", and the artifact left behind has to say which side
// of the commit that happened on.
//
//   - prepared: the conversion transaction was fully validated and the
//     evidence was persisted, but the commit had not been confirmed. The
//     source schema version decides what actually happened.
//   - committed: the source is the owned journal this report describes.
//   - rolled_back: the attempt failed before commit; the source is still the
//     complete legacy journal.
const (
	OwnerMigrationStatusPrepared   = "prepared"
	OwnerMigrationStatusCommitted  = "committed"
	OwnerMigrationStatusRolledBack = "rolled_back"
)

// OwnerMigrationReport is the external recovery evidence written beside the
// verified backup.
//
// Every field here is allowlisted. Record identifiers appear only through
// safeDiagnosticValue's restricted alphabet (anything else becomes a SHA-256
// reference), and no field carries a credential, an email address, a display
// name, an item name, a price, or an operator configuration document.
//
// The two deliberate exceptions are JournalPath and BackupPath, which are
// recorded verbatim because recovery needs them: FinishOwnerMigrationReport
// establishes an interrupted attempt's outcome by reading the schema version
// of the journal this report names, and an operator restoring from the backup
// needs to know which file it was taken from. An absolute path can carry a
// home-directory name, so the artifact is owner-only and should be handled
// like any other operational log rather than pasted into a public issue.
type OwnerMigrationReport struct {
	ReportVersion string `json:"report_version"`
	Status        string `json:"status"`
	StatusDetail  string `json:"status_detail"`
	// FinalizedBy distinguishes the converter finishing its own report from a
	// later recovery run finishing an interrupted one.
	FinalizedBy   string `json:"finalized_by,omitempty"`
	PreparedAtMS  int64  `json:"prepared_at_ms"`
	FinalizedAtMS *int64 `json:"finalized_at_ms"`

	JournalPath   string `json:"journal_path"`
	BackupPath    string `json:"backup_path"`
	SourceVersion int    `json:"source_schema_version"`
	TargetVersion int    `json:"target_schema_version"`
	OwnerID       string `json:"owner_account_id"`

	TableCounts      []OwnerMigrationReportCount `json:"table_counts"`
	SourceIntegrity  OwnerMigrationIntegrity     `json:"source_integrity"`
	TargetIntegrity  OwnerMigrationIntegrity     `json:"target_integrity"`
	BackupVerified   OwnerMigrationBackupReport  `json:"backup_verification"`
	RunMappings      []OwnerMigrationReportRun   `json:"run_mappings"`
	DecisionMappings []OwnerMigrationReportID    `json:"decision_mappings"`

	RetainedDecisionIDs  int64            `json:"retained_decision_ids"`
	RecoveredScoreTimes  int              `json:"recovered_score_times"`
	ScoreTimeEvidence    map[string]int   `json:"score_time_evidence_categories"`
	NullDeviceProvenance map[string]int64 `json:"null_device_provenance"`
	// NormalizedUnits is the fixed timestamp policy this converter applied,
	// not a measurement of these rows. It is recorded because the report is
	// what somebody reads years later beside a backup whose columns are
	// spelled differently from the journal's, and "which way did the units
	// go?" is the first question they will have.
	NormalizedUnits []string `json:"normalized_timestamp_units"`
}

type OwnerMigrationReportCount struct {
	Table     string `json:"table"`
	Source    int64  `json:"source"`
	Converted int64  `json:"converted"`
	Unchanged bool   `json:"unchanged,omitempty"`
}

type OwnerMigrationIntegrity struct {
	IntegrityCheck  string `json:"integrity_check"`
	ForeignKeyCheck string `json:"foreign_key_check"`
}

type OwnerMigrationBackupReport struct {
	Verified        bool   `json:"verified"`
	SchemaVersion   int    `json:"schema_version"`
	ShapeMatched    bool   `json:"shape_matched"`
	CountsMatched   bool   `json:"counts_matched"`
	IntegrityCheck  string `json:"integrity_check"`
	ForeignKeyCheck string `json:"foreign_key_check"`
	Detail          string `json:"detail,omitempty"`
}

type OwnerMigrationReportRun struct {
	SourceRunID       int64  `json:"source_run_id"`
	TargetRunID       int64  `json:"target_run_id"`
	CreatedAtMS       int64  `json:"created_at_ms"`
	ScoreGeneratedMS  *int64 `json:"score_generated_at_ms"`
	ScoreTimeEvidence string `json:"score_time_evidence"`
}

type OwnerMigrationReportID struct {
	SourceRowID    int64  `json:"source_row_id"`
	OldIDReference string `json:"old_decision_id"`
	NewID          string `json:"new_decision_id"`
	Reason         string `json:"reason"`
}

// ownerMigrationReportMode is the mode the conversion report is born with.
// It names Account identifiers and the shape of somebody's trading record, so
// it is as private as the journal it describes.
const ownerMigrationReportMode fs.FileMode = 0o600

// ownerMigrationReportPartSuffix names the scratch file a rewrite goes through
// before it is renamed over the report. The rename is atomic, so a reader
// never sees a half-written recovery artifact and an interrupted rewrite
// leaves the previous one intact.
const ownerMigrationReportPartSuffix = ".part"

// ownerMigrationReportFile owns one attempt's report artifact.
//
// It exists to keep two rules that are easy to state and easy to lose: this
// attempt never overwrites a report it did not create, and every rewrite after
// that is atomic. So the first write CLAIMS the path exclusively -- if
// something is already there, that is somebody's recovery evidence and the
// attempt fails rather than replacing it -- and subsequent writes, which are
// how "prepared" becomes "committed" or "rolled_back", go through a scratch
// file and a rename.
//
// The alternative, checking that the path is free and then writing it later,
// is the check that stops being true between the looking and the writing.
type ownerMigrationReportFile struct {
	path    string
	created bool
}

func (f *ownerMigrationReportFile) persist(report *OwnerMigrationReport) error {
	if f.created {
		return rewriteOwnerMigrationReport(f.path, report)
	}
	if err := createOwnerMigrationReport(f.path, report); err != nil {
		return err
	}
	f.created = true
	return nil
}

// createOwnerMigrationReport writes the first version of an attempt's report,
// claiming the path with O_EXCL so an existing artifact is never replaced.
func createOwnerMigrationReport(reportPath string, report *OwnerMigrationReport) error {
	encoded, err := encodeOwnerMigrationReport(report)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(reportPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, ownerMigrationReportMode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("owner migration: a conversion report already exists at %s; choose a new backup path or move the existing recovery artifacts aside", reportPath)
		}
		return fmt.Errorf("owner migration: create conversion report: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		f.Close()
		return fmt.Errorf("owner migration: write conversion report: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("owner migration: flush conversion report: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("owner migration: close conversion report: %w", err)
	}
	return syncDirectory(filepath.Dir(reportPath))
}

// rewriteOwnerMigrationReport replaces a report this attempt already wrote.
// The rename is atomic, so a reader never sees a half-written recovery
// artifact and an interrupted rewrite leaves the previous one intact.
func rewriteOwnerMigrationReport(reportPath string, report *OwnerMigrationReport) error {
	encoded, err := encodeOwnerMigrationReport(report)
	if err != nil {
		return err
	}
	partPath := reportPath + ownerMigrationReportPartSuffix
	f, err := os.OpenFile(partPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, ownerMigrationReportMode)
	if err != nil {
		return fmt.Errorf("owner migration: create conversion report: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		f.Close()
		os.Remove(partPath)
		return fmt.Errorf("owner migration: write conversion report: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(partPath)
		return fmt.Errorf("owner migration: flush conversion report: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(partPath)
		return fmt.Errorf("owner migration: close conversion report: %w", err)
	}
	// A scratch file left by an earlier interrupted rewrite may carry a mode
	// the process umask widened; restate it.
	if err := os.Chmod(partPath, ownerMigrationReportMode); err != nil {
		os.Remove(partPath)
		return fmt.Errorf("owner migration: restrict conversion report permissions: %w", err)
	}
	if err := os.Rename(partPath, reportPath); err != nil {
		os.Remove(partPath)
		return fmt.Errorf("owner migration: publish conversion report: %w", err)
	}
	return syncDirectory(filepath.Dir(reportPath))
}

func encodeOwnerMigrationReport(report *OwnerMigrationReport) ([]byte, error) {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("owner migration: encode conversion report: %w", err)
	}
	return append(encoded, '\n'), nil
}

// readOwnerMigrationReport loads a report written by an earlier attempt.
func readOwnerMigrationReport(reportPath string) (*OwnerMigrationReport, error) {
	body, err := os.ReadFile(reportPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("owner migration: no conversion report at %s; a conversion that prepared one would have left it beside the backup", reportPath)
		}
		return nil, fmt.Errorf("owner migration: read conversion report: %w", err)
	}
	var report OwnerMigrationReport
	if err := json.Unmarshal(body, &report); err != nil {
		return nil, fmt.Errorf("owner migration: %s is not a readable conversion report: %w", reportPath, err)
	}
	if report.ReportVersion != OwnerMigrationReportVersion {
		return nil, fmt.Errorf("owner migration: %s reports format %q, not the supported %q",
			reportPath, safeDiagnosticText(report.ReportVersion), OwnerMigrationReportVersion)
	}
	switch report.Status {
	case OwnerMigrationStatusPrepared, OwnerMigrationStatusCommitted, OwnerMigrationStatusRolledBack:
	default:
		return nil, fmt.Errorf("owner migration: %s records an unrecognized status %q", reportPath, safeDiagnosticText(report.Status))
	}
	return &report, nil
}
