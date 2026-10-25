package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"filippo.io/age"

	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/journalbackup"
)

// newJournalBackupCmd writes one encrypted artifact of the journal while
// flip web keeps serving (docs/journal-backup.md). It takes public recipients
// only: there is no identity or passphrase flag, so the host that runs it can
// never decrypt what it wrote. market.db is a rebuildable cache and is never
// included.
func newJournalBackupCmd() *cobra.Command {
	var configPath, recipientsPath, outDir string
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Write an age-encrypted, consistent snapshot of the journal to a new file",
		Long: "Snapshots journal.db through SQLite while flip web keeps serving, checks the snapshot's " +
			"integrity and schema version, and encrypts it to every public recipient in --recipients " +
			"as a new, uniquely named file in --out. See docs/journal-backup.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&recipientsPath, "recipients", "", "age recipients file listing public recipients only")
	cmd.Flags().StringVar(&outDir, "out", "", "existing directory the artifact is written to")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return safeBackupError("--config", err)
		}
		// A signal interrupts the snapshot instead of killing the process, so
		// the plaintext copy is still removed.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runJournalBackup(ctx, cmd.OutOrStdout(), cfg.JournalPath, recipientsPath, outDir, nowMillis())
	}
	return cmd
}

// runJournalBackup checks every setting before touching the journal, then
// snapshots, encrypts and removes the snapshot whatever the outcome. Its
// output names the artifact, its size and schema version, and nothing from
// the journal.
func runJournalBackup(ctx context.Context, out io.Writer, journalPath, recipientsPath, outDir string, nowMs int64) error {
	recipients, err := loadRecipients(recipientsPath)
	if err != nil {
		return err
	}
	if err := requireDirectory(outDir); err != nil {
		return err
	}
	snapshot, err := journal.TakeSnapshot(ctx, journalPath)
	if err != nil {
		return safeBackupError("journal_path", err)
	}
	artifact, err := encryptSnapshot(ctx, snapshot, outDir, nowMs, recipients)
	removeErr := removeBackupSnapshot(snapshot)
	if err != nil {
		err = safeBackupError("--out", err)
	}
	if removeErr != nil {
		err = errors.Join(err, errors.New("plaintext snapshot cleanup failed"))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "journal backup %s: %d bytes, schema version %d\n", artifact.Path, artifact.Size, snapshot.SchemaVersion)
	return nil
}

func encryptSnapshot(ctx context.Context, snapshot *journal.Snapshot, outDir string, nowMs int64, recipients []age.Recipient) (journalbackup.Artifact, error) {
	f, err := os.Open(snapshot.Path)
	if err != nil {
		return journalbackup.Artifact{}, err
	}
	defer f.Close()
	return writeBackupArtifact(ctx, outDir, journalbackup.Manifest{
		SchemaVersion: snapshot.SchemaVersion,
		SnapshotAtMs:  nowMs,
	}, f, recipients)
}

var writeBackupArtifact = journalbackup.Write
var removeBackupSnapshot = (*journal.Snapshot).Remove

func safeBackupError(setting string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", setting, ctxError(err))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: no such file or directory", setting)
	}
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%s: permission denied", setting)
	}
	if setting == "journal_path" {
		if errors.Is(err, fs.ErrInvalid) {
			return fmt.Errorf("%s: invalid journal", setting)
		}
		if strings.Contains(err.Error(), "user_version") {
			return fmt.Errorf("%s: snapshot has an incompatible user_version", setting)
		}
		return fmt.Errorf("%s: snapshot failed", setting)
	}
	if setting == "--config" {
		return fmt.Errorf("%s: invalid configuration", setting)
	}
	return fmt.Errorf("%s: could not write artifact", setting)
}

func ctxError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return context.DeadlineExceeded
}

// loadRecipients and requireDirectory name the flag and the reason, never
// the value: an operator who points --recipients at an identity file must not
// see any of it echoed.
func loadRecipients(path string) ([]age.Recipient, error) {
	if path == "" {
		return nil, errors.New("--recipients is required: an age recipients file of public keys")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("--recipients: %w", withoutPath(err))
	}
	defer f.Close()
	recipients, err := journalbackup.ParseRecipients(f)
	if err != nil {
		return nil, fmt.Errorf("--recipients: %w", err)
	}
	return recipients, nil
}

func requireDirectory(path string) error {
	if path == "" {
		return errors.New("--out is required: an existing directory for the artifact")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("--out: %w", withoutPath(err))
	}
	if !info.IsDir() {
		return errors.New("--out: not a directory")
	}
	return nil
}

func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}
