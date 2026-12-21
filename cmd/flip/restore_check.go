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

	"filippo.io/age"
	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

// restore-check turns a downloaded backup into a copy no server could use to
// revive a deleted Account or a retired credential (docs/account-deletion.md).
// It runs on the operator's trusted machine, where the backup identity is,
// and never on a path that already exists: everything that makes the copy
// safe happens in a private directory beside the destination, and only a
// copy that passed every stage is linked into place. Promoting it to a
// serving deployment stays a separate, deliberate step.
//
// Its report is counts and outcomes only. The journal it decrypts holds every
// Account's personal data, so no output names an email, Account id, token or
// hash, and errors that could carry one are redacted.

func newAccountsRestoreCheckCmd() *cobra.Command {
	var configPath string
	var opts restoreCheckOptions
	cmd := &cobra.Command{
		Use:   "restore-check",
		Short: "Restore a backup into a new path with every deletion reapplied and every credential retired",
		Long: "Decrypts --backup with --identity in a private directory beside --destination, reapplies " +
			"the Deletion receipts carried by --receipts-from (default: the backup itself), retires every " +
			"password, Browser session, Plugin credential, authorization code and pending Account action, opens the " +
			"copy through the normal journal open path and checks it, then moves it to --destination, " +
			"which must not exist. Pass the newest backup as --receipts-from. See docs/account-deletion.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&opts.backupPath, "backup", "", "the downloaded backup artifact to restore")
	cmd.Flags().StringVar(&opts.receiptsPath, "receipts-from", "", "a backup at least as new whose Deletion receipts are reapplied (default: --backup)")
	cmd.Flags().StringVar(&opts.identityPath, "identity", "", "the age identity file that decrypts the backups")
	cmd.Flags().StringVar(&opts.destination, "destination", "", "new path for the checked journal; must not exist")
	cmd.Flags().StringVar(&opts.currentPath, "current-journal", "", currentJournalHelp)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if _, err := resolveConfig(configPath, 0, false, 0, false, nil); err != nil {
			return err
		}
		// A signal ends the run through the context, so the private
		// directory and its plaintext are still removed.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runRestoreCheck(ctx, cmd.OutOrStdout(), opts, nowMillis())
	}
	return cmd
}

type restoreCheckOptions struct {
	backupPath, receiptsPath, identityPath, destination string
	currentPath                                         string
	lookupCustomers                                     func(context.Context, []auth.UserID) (map[auth.UserID]string, error)
}

const restoreNotWritten = "nothing was written to --destination"
const currentJournalHelp = "independently confirmed current journal for verified password resets (default: keep all restored Accounts closed)"

func reportRestoreAccess(out io.Writer, cleanup journal.RestoreCleanup) {
	fmt.Fprintf(out, "Access: all passwords retired. %d Account(s) eligible for a fresh password reset, %d closed.\n",
		cleanup.Recoverable, cleanup.Accounts-cleanup.Recoverable)
}

func runRestoreCheck(ctx context.Context, out io.Writer, opts restoreCheckOptions, nowMs int64) error {
	if opts.backupPath == "" {
		return errors.New("--backup is required: the backup artifact to restore")
	}
	if opts.identityPath == "" {
		return errors.New("--identity is required: the age identity file that decrypts the backup")
	}
	parent, err := requireNewDestination(opts.destination)
	if err != nil {
		return err
	}
	identities, err := loadIdentities(opts.identityPath)
	if err != nil {
		return err
	}

	var source *journalbackup.Contents
	if opts.receiptsPath != "" {
		c, err := readArtifact(ctx, "--receipts-from", opts.receiptsPath, identities, nil)
		if err != nil {
			return err
		}
		if !c.HasReceipts {
			return fmt.Errorf("--receipts-from: the artifact carries no Deletion receipts; %s", restoreNotWritten)
		}
		source = &c
	}

	// MkdirTemp creates the directory 0700, beside the destination so the
	// final link stays on one filesystem.
	private, err := os.MkdirTemp(parent, ".restore-check-")
	if err != nil {
		return fmt.Errorf("--destination: cannot create a private directory beside it: %w", withoutPath(err))
	}
	defer os.RemoveAll(private)
	staged := filepath.Join(private, "journal.db")

	backup, err := extractBackup(ctx, opts.backupPath, identities, staged)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Decrypted backup: schema version %d, snapshot %s.\n", backup.Manifest.SchemaVersion, formatMs(backup.Manifest.SnapshotAtMs))
	switch {
	case source == nil && !backup.HasReceipts:
		return fmt.Errorf("--backup carries no Deletion receipts; pass the newest backup as --receipts-from; %s", restoreNotWritten)
	case source == nil:
		source = &backup
		fmt.Fprintf(out, "Receipts: %d Deletion receipt(s) from the backup itself.\n", len(source.Receipts))
	case source.Manifest.SnapshotAtMs < backup.Manifest.SnapshotAtMs:
		return fmt.Errorf("--receipts-from was taken at %s, before the backup at %s; pass a backup at least as new; %s",
			formatMs(source.Manifest.SnapshotAtMs), formatMs(backup.Manifest.SnapshotAtMs), restoreNotWritten)
	default:
		fmt.Fprintf(out, "Receipts: %d Deletion receipt(s) from the receipts source, snapshot %s.\n", len(source.Receipts), formatMs(source.Manifest.SnapshotAtMs))
	}
	deleted := make([]auth.UserID, 0, len(source.Receipts))
	for _, r := range source.Receipts {
		deleted = append(deleted, r.AccountID)
	}

	lookup := opts.lookupCustomers
	if lookup == nil {
		lookup = resolveRestoreCustomers
	}
	cleanup, pending, err := prepareRestoredCopy(ctx, out, staged, backup.Manifest.SchemaVersion, deleted, opts.currentPath, lookup, nowMs)
	if err != nil {
		return fmt.Errorf("%s; %s", redactAccounts(err, deleted), restoreNotWritten)
	}
	fmt.Fprintf(out, "Reapplied %d receipt(s): %d Account(s) erased, %d already absent, %d Cancellation obligation(s) retained.\n",
		len(deleted), cleanup.Erased, cleanup.AlreadyAbsent, cleanup.BillingRetained)
	r := cleanup.Retired
	fmt.Fprintf(out, "Retired credentials: %d Browser session(s), %d Plugin session(s) with their access and refresh tokens, "+
		"%d refresh recovery result(s), %d approved authorization code(s), %d pending Plugin request(s), %d Account action(s).\n",
		r.BrowserSessions, r.PluginSessions, r.RefreshRecoveries, r.PluginAuthorizationCodes, r.PluginRequests, r.AccountActions)
	reportRestoreAccess(out, cleanup)
	fmt.Fprintf(out, "Checks passed: integrity, foreign keys, schema version %d.\n", journal.SchemaVersion)

	if err := promoteStaged(staged, opts.destination, syncDir, os.Remove); err != nil {
		return err
	}
	fmt.Fprintf(out, "Billing: %d Stripe cancellation(s) pending; flip web attempts them when it starts.\n", pending)
	fmt.Fprintf(out, "Restored copy written to %s. Promote it only with every journal writer stopped.\n", opts.destination)
	return nil
}

// requireNewDestination refuses a destination that exists in any form,
// including a dangling symlink, and returns its directory.
func requireNewDestination(path string) (string, error) {
	if path == "" {
		return "", errors.New("--destination is required: a new path for the checked journal")
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("--destination already exists; restore-check only writes a new path; %s", restoreNotWritten)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("--destination: %w", withoutPath(err))
	}
	parent := filepath.Dir(path)
	info, err := os.Stat(parent)
	if err != nil {
		return "", fmt.Errorf("--destination: its directory: %w", withoutPath(err))
	}
	if !info.IsDir() {
		return "", errors.New("--destination: its parent is not a directory")
	}
	return parent, nil
}

// loadIdentities never quotes the file: it holds the key to every backup.
func loadIdentities(path string) ([]age.Identity, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("--identity: %w", withoutPath(err))
	}
	defer f.Close()
	ids, err := journalbackup.ParseIdentities(f)
	if err != nil {
		return nil, fmt.Errorf("--identity: %w", err)
	}
	return ids, nil
}

func readArtifact(ctx context.Context, flag, path string, identities []age.Identity, journalOut io.Writer) (journalbackup.Contents, error) {
	f, err := os.Open(path)
	if err != nil {
		return journalbackup.Contents{}, fmt.Errorf("%s: %w; %s", flag, withoutPath(err), restoreNotWritten)
	}
	defer f.Close()
	c, err := journalbackup.Read(ctx, f, identities, journalOut)
	switch {
	case err == nil:
		return c, nil
	case errors.Is(err, journalbackup.ErrNoMatchingIdentity):
		return journalbackup.Contents{}, fmt.Errorf("%s: --identity does not decrypt it; %s", flag, restoreNotWritten)
	case errors.Is(err, journalbackup.ErrUnreadable):
		return journalbackup.Contents{}, fmt.Errorf("%s: not a complete, readable backup artifact; %s", flag, restoreNotWritten)
	case ctx.Err() != nil:
		return journalbackup.Contents{}, fmt.Errorf("%s: %w; %s", flag, ctxError(err), restoreNotWritten)
	default:
		if writeErr, ok := errors.AsType[*journalbackup.JournalWriteError](err); ok {
			return journalbackup.Contents{}, fmt.Errorf("%s: cannot write the decrypted journal: %w; %s", flag, withoutPath(writeErr.Cause), restoreNotWritten)
		}
		return journalbackup.Contents{}, fmt.Errorf("%s: cannot read the backup: %w; %s", flag, withoutPath(err), restoreNotWritten)
	}
}

func extractBackup(ctx context.Context, artifact string, identities []age.Identity, staged string) (journalbackup.Contents, error) {
	f, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return journalbackup.Contents{}, fmt.Errorf("--destination: cannot stage the copy: %w; %s", withoutPath(err), restoreNotWritten)
	}
	c, err := readArtifact(ctx, "--backup", artifact, identities, f)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	return c, err
}

// prepareRestoredCopy runs the stages that change the staged copy: the
// normal open path (which upgrades an older schema and refuses a newer one),
// the receipts and credential retirement in one transaction, and the final
// checks. The journal is closed before it returns, leaving one file.
func prepareRestoredCopy(ctx context.Context, out io.Writer, staged string, snapshotVersion int, deleted []auth.UserID, currentPath string, lookup func(context.Context, []auth.UserID) (map[auth.UserID]string, error), nowMs int64) (journal.RestoreCleanup, int, error) {
	customers, err := lookup(ctx, deleted)
	if err != nil {
		return journal.RestoreCleanup{}, 0, fmt.Errorf("cannot verify Stripe Customers for restore: %w", err)
	}
	j, err := journal.Open(staged)
	if err != nil {
		return journal.RestoreCleanup{}, 0, fmt.Errorf("open the restored copy: %w", err)
	}
	defer j.Close()
	if snapshotVersion < journal.SchemaVersion {
		fmt.Fprintf(out, "Opened: upgraded schema version %d to %d.\n", snapshotVersion, journal.SchemaVersion)
	} else {
		fmt.Fprintf(out, "Opened: schema version %d.\n", journal.SchemaVersion)
	}
	cleanup, err := j.ReapplyDeletions(ctx, deleted, customers, currentPath, nowMs)
	if err != nil {
		return journal.RestoreCleanup{}, 0, fmt.Errorf("reapply Deletion receipts and retire credentials: %w", err)
	}
	if err := j.CheckRestoredCopy(ctx); err != nil {
		return journal.RestoreCleanup{}, 0, fmt.Errorf("check the restored copy: %w", err)
	}
	pending, err := j.BillingCancellationsPending(ctx)
	if err != nil {
		return journal.RestoreCleanup{}, 0, err
	}
	if err := j.Close(); err != nil {
		return journal.RestoreCleanup{}, 0, fmt.Errorf("close the restored copy: %w", err)
	}
	if info, err := os.Stat(staged + "-wal"); err == nil && info.Size() > 0 {
		return journal.RestoreCleanup{}, 0, errors.New("the restored copy kept uncheckpointed WAL frames")
	}
	return cleanup, pending, nil
}

// promoteStaged links the checked copy to the destination. A link, unlike a
// rename, refuses to replace a path that appeared while the check ran.
func promoteStaged(staged, destination string, syncParent, remove func(string) error) error {
	if err := os.Link(staged, destination); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("--destination appeared while the check ran; %s", restoreNotWritten)
		}
		return fmt.Errorf("--destination: %w; %s", withoutLinkPath(err), restoreNotWritten)
	}
	parent := filepath.Dir(destination)
	if err := syncParent(parent); err != nil {
		if rollbackErr := rollbackRestore(staged, destination, syncParent, remove); rollbackErr != nil {
			return fmt.Errorf("--destination: sync its directory: %w; rollback: %w; publication uncertain, do not promote this path; retry with a new destination", withoutPath(err), rollbackErr)
		}
		return fmt.Errorf("--destination: sync its directory: %w; restored copy removed", withoutPath(err))
	}
	return nil
}

// Avoid removing a different file if the destination changed during sync.
// The unlink itself also needs a directory sync to survive a crash.
func rollbackRestore(staged, destination string, syncParent, remove func(string) error) error {
	source, err := os.Lstat(staged)
	if err != nil {
		return withoutPath(err)
	}
	target, err := os.Lstat(destination)
	if err != nil {
		return withoutPath(err)
	}
	if !os.SameFile(source, target) {
		return errors.New("destination changed")
	}
	if err := remove(destination); err != nil {
		return fmt.Errorf("remove restored copy: %w", withoutPath(err))
	}
	if err := syncParent(filepath.Dir(destination)); err != nil {
		return fmt.Errorf("sync removal: %w", withoutPath(err))
	}
	return nil
}

func withoutLinkPath(err error) error {
	if linkErr, ok := errors.AsType[*os.LinkError](err); ok {
		return linkErr.Err
	}
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// redactAccounts removes receipt Account ids from an error: erasure names
// the Account it failed on, which the operator can find in the ledger.
func redactAccounts(err error, ids []auth.UserID) string {
	msg := err.Error()
	for _, id := range ids {
		msg = strings.ReplaceAll(msg, string(id), "<receipt Account>")
	}
	return msg
}
