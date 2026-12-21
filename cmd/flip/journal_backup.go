package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/artifactstore"
	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

// newJournalBackupCmd writes one encrypted artifact of the journal while
// flip web keeps serving (docs/journal-backup.md), and with --publish sends it
// to the off-host artifact store. It takes public recipients only: there is
// no identity or passphrase flag, so the host that runs it can never decrypt
// what it wrote. market.db is a rebuildable cache and is never included.
//
// Every artifact also carries the Deletion receipt ledger, read after the
// snapshot: a receipt is recorded before its erasure commits, so the copy
// holds a receipt for every erasure the snapshot reflects, and
// `flip accounts restore-check` reapplies them from the newest artifact.
func newJournalBackupCmd() *cobra.Command {
	var configPath string
	var opts backupOptions
	var publish bool
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Write an age-encrypted, consistent snapshot of the journal to a new file or off-host storage",
		Long: "Snapshots journal.db through SQLite while flip web keeps serving, checks the snapshot's " +
			"integrity and schema version, and encrypts it with the Deletion receipts in --ledger to every " +
			"public recipient in --recipients " +
			"as a new, uniquely named file in --out. --publish also sends it to the S3-compatible " +
			"bucket the FLIP_BACKUP_S3_* environment names, under hourly/ and, once per UTC day, " +
			"daily/. See docs/journal-backup.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&opts.recipientsPath, "recipients", "", "age recipients file listing public recipients only")
	cmd.Flags().StringVar(&opts.outDir, "out", "", "existing directory the artifact is written to and kept in")
	cmd.Flags().StringVar(&opts.ledgerPath, "ledger", "", "Deletion receipt ledger file, outside the journal directory")
	cmd.Flags().BoolVar(&publish, "publish", false, "publish the artifact to the FLIP_BACKUP_S3_* bucket")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return safeBackupError("--config", err)
		}
		opts.journalPath = cfg.JournalPath
		if publish {
			storeCfg, err := artifactstore.LoadConfig(os.Getenv)
			if err != nil {
				return err
			}
			opts.store = artifactstore.NewS3(storeCfg)
		}
		// A signal interrupts the snapshot instead of killing the process, so
		// the plaintext copy is still removed.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runJournalBackup(ctx, cmd.OutOrStdout(), opts, nowMillis())
	}
	return cmd
}

// backupOptions are one run's settings. At least one of outDir and store
// names where the artifact goes.
type backupOptions struct {
	journalPath, recipientsPath, ledgerPath string
	// outDir keeps the artifact; without it the artifact is staged beside
	// the journal only until it is published.
	outDir string
	store  artifactstore.Publisher
}

// backupRetryDelays are the waits between attempts within one run. A run
// that still fails exits non-zero and keeps no retry state: the next
// scheduled run starts fresh.
var backupRetryDelays = []time.Duration{2 * time.Second, 8 * time.Second}

// runJournalBackup checks every setting before touching the journal, then
// snapshots, encrypts and removes the snapshot whatever the outcome, and
// publishes the artifact when a store is configured. Its output names the
// artifact, its size and schema version, and nothing from the journal.
func runJournalBackup(ctx context.Context, out io.Writer, opts backupOptions, nowMs int64) error {
	recipients, err := loadRecipients(opts.recipientsPath)
	if err != nil {
		return err
	}
	ledger, err := loadBackupLedger(opts.ledgerPath, opts.journalPath)
	if err != nil {
		return err
	}
	if opts.outDir == "" && opts.store == nil {
		return errors.New("--out or --publish is required: an existing directory for the artifact, or the FLIP_BACKUP_S3_* bucket")
	}
	dir := opts.outDir
	if dir != "" {
		if err := requireDirectory(dir); err != nil {
			return err
		}
	} else {
		// Staged beside the journal, like the snapshot, so it never lands in
		// a shared temporary directory. It is encrypted; it is removed anyway
		// because the bucket now holds it.
		staging, err := os.MkdirTemp(filepath.Dir(opts.journalPath), ".journal-artifact-*")
		if err != nil {
			return safeBackupError("journal_path", err)
		}
		defer os.RemoveAll(staging)
		dir = staging
	}

	var artifact journalbackup.Artifact
	var version, receipts int
	for attempt := 0; ; attempt++ {
		var retry bool
		artifact, version, receipts, retry, err = backupOnce(ctx, opts.journalPath, ledger, dir, nowMs, recipients)
		if err == nil || !retry || attempt == len(backupRetryDelays) {
			break
		}
		if waitErr := sleepContext(ctx, backupRetryDelays[attempt]); waitErr != nil {
			return safeBackupError("journal_path", waitErr)
		}
	}
	if err != nil {
		return err
	}
	name := artifact.Path
	if opts.outDir == "" {
		name = filepath.Base(artifact.Path)
	}
	fmt.Fprintf(out, "journal backup %s: %d bytes, schema version %d, %d deletion receipt(s)\n", name, artifact.Size, version, receipts)
	if opts.store == nil {
		return nil
	}
	return publishArtifact(ctx, out, opts.store, artifact, nowMs)
}

// backupOnce is one attempt at a snapshot and its artifact. Its errors are
// already sanitized; retry reports whether another attempt could succeed.
func backupOnce(ctx context.Context, journalPath string, ledger *deletionledger.Ledger, dir string, nowMs int64, recipients []age.Recipient) (artifact journalbackup.Artifact, version, receiptCount int, retry bool, err error) {
	snapshot, err := journal.TakeSnapshot(ctx, journalPath)
	if err != nil {
		return journalbackup.Artifact{}, 0, 0, transientBackupError(err), safeBackupError("journal_path", err)
	}
	receipts, err := ledger.ExistingReceipts()
	if err != nil {
		return journalbackup.Artifact{}, 0, 0, false, errors.Join(ledgerSettingError(err), removeBackupSnapshot(snapshot))
	}
	artifact, err = encryptSnapshot(ctx, snapshot, receipts, dir, nowMs, recipients)
	removeErr := removeBackupSnapshot(snapshot)
	retry = err != nil && transientBackupError(err)
	if err != nil {
		err = safeBackupError("--out", err)
	}
	if removeErr != nil {
		// Another attempt would only leave a second plaintext copy behind.
		retry = false
		err = errors.Join(err, errors.New("plaintext snapshot cleanup failed"))
	}
	return artifact, snapshot.SchemaVersion, len(receipts), retry, err
}

// transientBackupError reports whether err, before sanitizing, could pass on
// another attempt. A missing or unreadable journal, one at another schema
// version, a refused directory and a cancellation fail the same way again.
func transientBackupError(err error) bool {
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) && !errors.Is(err, fs.ErrInvalid) &&
		!strings.Contains(err.Error(), "user_version")
}

// publishArtifact creates the artifact under the hourly prefix, then asks for
// the day's daily name, which only the first run of the UTC day gets.
func publishArtifact(ctx context.Context, out io.Writer, store artifactstore.Publisher, artifact journalbackup.Artifact, nowMs int64) error {
	f, err := os.Open(artifact.Path)
	if err != nil {
		return safeBackupError("--out", err)
	}
	defer f.Close()
	hourly := journalbackup.HourlyPrefix + filepath.Base(artifact.Path)
	if err := publishWithRetries(ctx, store, hourly, f, artifact.Size); err != nil {
		return err
	}
	fmt.Fprintf(out, "published %s\n", hourly)
	daily := journalbackup.DailyKey(time.UnixMilli(nowMs))
	err = publishWithRetries(ctx, store, daily, f, artifact.Size)
	if errors.Is(err, artifactstore.ErrExists) {
		fmt.Fprintf(out, "%s was already published by an earlier run today\n", daily)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "published %s\n", daily)
	return nil
}

func publishWithRetries(ctx context.Context, store artifactstore.Publisher, key string, body io.ReaderAt, size int64) error {
	for attempt := 0; ; attempt++ {
		err := store.Publish(ctx, key, body, size)
		if err == nil {
			return nil
		}
		if attempt > 0 && errors.Is(err, artifactstore.ErrExists) {
			// An earlier attempt got no answer but its write landed: the
			// hourly name is this run's own, and a daily name taken means the
			// day's daily exists, which is all this asked for.
			return nil
		}
		if !artifactstore.Retryable(err) || attempt == len(backupRetryDelays) {
			if attempt > 0 {
				return fmt.Errorf("publish %s: %w (after %d attempts)", key, err, attempt+1)
			}
			return fmt.Errorf("publish %s: %w", key, err)
		}
		if waitErr := sleepContext(ctx, backupRetryDelays[attempt]); waitErr != nil {
			return fmt.Errorf("publish %s: %w", key, waitErr)
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func encryptSnapshot(ctx context.Context, snapshot *journal.Snapshot, receipts []deletionledger.Receipt, outDir string, nowMs int64, recipients []age.Recipient) (journalbackup.Artifact, error) {
	f, err := os.Open(snapshot.Path)
	if err != nil {
		return journalbackup.Artifact{}, err
	}
	defer f.Close()
	return writeBackupArtifact(ctx, outDir, journalbackup.Manifest{
		SchemaVersion: snapshot.SchemaVersion,
		SnapshotAtMs:  nowMs,
	}, receipts, f, recipients)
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

// loadBackupLedger checks the ledger is readable before anything is snapshotted.
func loadBackupLedger(path, journalPath string) (*deletionledger.Ledger, error) {
	if path == "" {
		return nil, errors.New("--ledger is required: the Deletion receipt ledger every backup carries")
	}
	ledger, err := deletionledger.Open(path, journalPath)
	if err != nil {
		return nil, ledgerSettingError(err)
	}
	if _, err := ledger.ExistingReceipts(); err != nil {
		return nil, ledgerSettingError(err)
	}
	return ledger, nil
}

func ledgerSettingError(err error) error {
	switch {
	case strings.Contains(err.Error(), "its directory must exist"):
		return errors.New("--ledger: its directory must exist")
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("--ledger: file does not exist; initialize it with `flip accounts deletion-ledger init --ledger <file>` before the first backup")
	case errors.Is(err, fs.ErrPermission):
		return errors.New("--ledger: permission denied")
	case strings.Contains(err.Error(), "outside the journal directory"):
		return errors.New("--ledger: must be outside the journal directory, where journal backups are written")
	default:
		return errors.New("--ledger: not a private (mode 0600) version 1 Deletion receipt ledger")
	}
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
