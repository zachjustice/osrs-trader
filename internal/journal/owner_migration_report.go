package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ownerMigrationReportMode is the mode the conversion report is born with.
// It names Account identifiers and the shape of somebody's trading record, so
// it is as private as the journal it describes.
const ownerMigrationReportMode fs.FileMode = 0o600

// ownerMigrationReportPartSuffix names the scratch file a rewrite goes through
// before it is renamed over the report. The rename is atomic, so a reader
// never sees a half-written recovery artifact and an interrupted rewrite
// leaves the previous one intact.
const ownerMigrationReportPartSuffix = ".part"

// persistOwnerMigrationReport writes the report to reportPath and flushes it,
// with the directory entry, out to storage.
//
// It writes through a scratch file and renames, which makes every write after
// the first one atomic. The rule that an EXISTING recovery artifact is never
// overwritten lives one level up, in the destination checks that refuse to
// start when reportPath is already there: within one attempt, replacing this
// run's own report is exactly how "prepared" becomes "committed".
func persistOwnerMigrationReport(reportPath string, report *OwnerMigrationReport) error {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("owner migration: encode conversion report: %w", err)
	}
	encoded = append(encoded, '\n')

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
	// An existing file may carry a mode an earlier umask widened; restate it.
	if err := os.Chmod(partPath, ownerMigrationReportMode); err != nil {
		os.Remove(partPath)
		return fmt.Errorf("owner migration: restrict conversion report permissions: %w", err)
	}
	if err := os.Rename(partPath, reportPath); err != nil {
		os.Remove(partPath)
		return fmt.Errorf("owner migration: publish conversion report: %w", err)
	}
	parent, err := os.Open(filepath.Dir(reportPath))
	if err != nil {
		return fmt.Errorf("owner migration: flush conversion report directory: %w", err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("owner migration: flush conversion report directory: %w", err)
	}
	return nil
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
