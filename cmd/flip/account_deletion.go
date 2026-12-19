package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/deletionledger"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// Account deletion is a local maintenance command for a verified emailed
// request, run while flip web and every other journal writer are stopped
// (docs/account-deletion.md). There is deliberately no HTTP route: the
// operator names the Account with --user and repeats it in --confirm, so
// neither a default nor a typo can select one.
//
// The Deletion receipt is written before the erasure transaction, so a
// deletion that commits always has the receipt a later restore needs. Stripe
// is called only after the commit; a failed attempt leaves the retained
// Cancellation obligation for flip web's billing sweep, and the command says
// so rather than reporting the deletion's billing work as done.

func nowMillis() int64 { return int64(clock.Now() * 1000) }

func newAccountsDeleteCmd() *cobra.Command {
	var configPath, rawUser, confirm, ledgerPath string
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Preview, then erase, one explicitly named Account",
		Long: "Without --confirm, prints a read-only preview of the Account and what erasing it removes. " +
			"With --confirm repeating the --user id and a --ledger path, records a Deletion receipt, " +
			"erases the Account and everything it owns in one transaction, and attempts any Stripe " +
			"cancellation it leaves. Stop flip web and every other journal writer first. " +
			"See docs/account-deletion.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&rawUser, "user", "", "Account id to delete, from flip accounts list")
	cmd.Flags().StringVar(&confirm, "confirm", "", "the same Account id again, to erase rather than preview")
	cmd.Flags().StringVar(&ledgerPath, "ledger", "", "Deletion receipt ledger file, outside the journal directory")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		userID, err := requireAccountID(rawUser)
		if err != nil {
			return err
		}
		if confirm != "" && confirm != string(userID) {
			return errors.New("--confirm does not match --user; nothing changed")
		}
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if confirm == "" {
			return previewAccountDeletion(cmd.Context(), out, cfg, userID)
		}
		if ledgerPath == "" {
			return errors.New("--ledger is required to delete; nothing changed")
		}
		ledger, err := deletionledger.Open(ledgerPath, cfg.JournalPath)
		if err != nil {
			return err
		}
		// A malformed Stripe setting fails before anything changes, so the
		// erasure is never left without the attempt it promised.
		canceler, err := loadBillingClient(os.Getenv("FLIP_WEB_ORIGIN"))
		if err != nil {
			return err
		}
		var c billingCanceler
		if canceler != nil {
			c = canceler
		}
		return deleteAccount(cmd.Context(), out, cfg, ledger, userID, c)
	}
	return cmd
}

func previewAccountDeletion(ctx context.Context, out io.Writer, cfg *config.Config, userID auth.UserID) error {
	journalPath := cfg.JournalPath
	j, err := journal.OpenExistingReadOnly(journalPath)
	if err != nil {
		return err
	}
	defer j.Close()
	p, err := j.AccountDeletionPreview(ctx, userID)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no account %s exists in %s; nothing changed", userID, journalPath)
	}
	u := p.User
	fmt.Fprintln(out, "Account deletion preview. Nothing has changed.")
	fmt.Fprintf(out, "  Account:       %s\n", u.UserID)
	fmt.Fprintf(out, "  Email:         %s\n", u.Email)
	fmt.Fprintf(out, "  Display name:  %s\n", u.DisplayName)
	fmt.Fprintf(out, "  Status, role:  %s, %s\n", u.Status, u.Role)
	fmt.Fprintf(out, "  Characters:    %d %s\n", len(p.Characters), strings.Join(p.Characters, ", "))
	fmt.Fprintf(out, "  Records:       %d Offers, %d Offer Observations, %d Recommendations, %d Decisions\n",
		p.Counts["ge_offers"], p.Counts["ge_offer_observations"], p.Counts["recommendations"], p.Counts["decisions"])
	fmt.Fprintf(out, "  Access:        %d Linked devices, %d Browser sessions, %d Plugin sessions, %d Account actions\n",
		p.Counts["plugin_devices"], p.Counts["browser_sessions"], p.Counts["plugin_sessions"], p.Counts["account_actions"])
	switch b := p.Billing; {
	case b == nil || (!b.HasSubscription && b.Capacity == 0):
		fmt.Fprintln(out, "  Paid access:   none")
	case !b.HasSubscription:
		// Only a Test Account holds capacity no Subscription paid for (ADR 0020).
		fmt.Fprintf(out, "  Paid access:   %d granted Character slot(s), no Subscription; deletion ends it.\n", b.Capacity)
	default:
		fmt.Fprintf(out, "  Paid access:   %d paid Character slot(s), Subscription %s, period ends %s.\n", b.Capacity, b.SubscriptionStatus, formatMs(b.PeriodEndMs))
		fmt.Fprintln(out, "                Deletion ends it immediately and cancels the Subscription, with no refund or proration.")
	}
	if p.LastActiveAdministrator {
		fmt.Fprintln(out, "Deletion will be refused: this is the last active administrator.")
		return nil
	}
	fmt.Fprintln(out, "To erase it, stop flip web and every other journal writer, then run:")
	fmt.Fprintf(out, "  flip accounts delete --user %s --confirm %s --ledger <ledger file>\n", u.UserID, u.UserID)
	return nil
}

func formatMs(ms int64) string {
	if ms <= 0 {
		return "unknown"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func deleteAccount(ctx context.Context, out io.Writer, cfg *config.Config, ledger *deletionledger.Ledger, userID auth.UserID, c billingCanceler) error {
	journalPath := cfg.JournalPath
	j, err := journal.Open(journalPath)
	if err != nil {
		return err
	}
	defer j.Close()
	p, err := j.AccountDeletionPreview(ctx, userID)
	if err != nil {
		return err
	}
	receipts, err := ledger.Receipts()
	if err != nil {
		return err
	}
	if p == nil {
		recorded := false
		for _, r := range receipts {
			recorded = recorded || r.AccountID == userID
		}
		if !recorded {
			return fmt.Errorf("no account %s exists in %s and the ledger has no receipt for it; nothing changed", userID, journalPath)
		}
		fmt.Fprintf(out, "Account %s is already erased; its Deletion receipt is in %s.\n", userID, ledger.Path())
		return reportBilling(ctx, out, j, c)
	}
	if p.LastActiveAdministrator {
		return fmt.Errorf("refusing to delete %s: it is the last active administrator; nothing changed", userID)
	}
	receipt, created, err := ledger.Record(userID, nowMillis())
	if err != nil {
		return fmt.Errorf("%w; nothing changed", err)
	}
	if created {
		fmt.Fprintf(out, "Recorded Deletion receipt for %s in %s.\n", userID, ledger.Path())
	} else {
		fmt.Fprintf(out, "Deletion receipt for %s was already recorded at %s.\n", userID, formatMs(receipt.RecordedAtMs))
	}
	erased, err := j.EraseAccount(ctx, userID, nowMillis())
	if err != nil {
		return fmt.Errorf("%w\nThe Account was not erased. Its receipt stays in the ledger; correct the problem and rerun the same command", err)
	}
	if erased.Erased {
		fmt.Fprintf(out, "Erased Account %s and everything it owned.\n", userID)
	}
	return reportBilling(ctx, out, j, c)
}

// billingCanceler is the one Stripe call deletion makes.
type billingCanceler interface {
	CancelCustomer(ctx context.Context, customerID, subscriptionID string) error
}

// reportBilling attempts every due Cancellation obligation and states what
// is still owed. Obligations name no Account, so the count covers every
// deleted Account still waiting on Stripe.
func reportBilling(ctx context.Context, out io.Writer, j *journal.Journal, c billingCanceler) error {
	due, err := j.BillingCancellationsDue(ctx, nowMillis())
	if err != nil {
		return err
	}
	if c != nil {
		for _, o := range due {
			if err := c.CancelCustomer(ctx, o.CustomerID, o.SubscriptionID); err != nil {
				fmt.Fprintf(out, "Stripe cancellation attempt %d failed: %v\n", o.Attempts+1, err)
				if err := j.DeferBillingCancellation(context.WithoutCancel(ctx), o.CustomerID, nowMillis()); err != nil {
					return err
				}
				continue
			}
			if _, err := j.ConfirmBillingCancellation(ctx, o.CustomerID, nowMillis()); err != nil {
				return err
			}
		}
	}
	pending, err := j.BillingCancellationsPending(ctx)
	if err != nil {
		return err
	}
	switch {
	case pending == 0:
		fmt.Fprintln(out, "Billing: nothing left to cancel.")
	case c == nil:
		fmt.Fprintf(out, "Billing: %d Stripe cancellation(s) pending. FLIP_STRIPE_* is not set here; flip web retries them when it starts.\n", pending)
	default:
		fmt.Fprintf(out, "Billing: %d Stripe cancellation(s) pending. flip web retries them with backoff; rerun this command to check.\n", pending)
	}
	return nil
}

func newDeletionLedgerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deletion-ledger",
		Short: "Initialize, show, prune, or reapply the Deletion receipt ledger",
	}
	cmd.AddCommand(newDeletionLedgerInitCmd(), newDeletionLedgerShowCmd(), newDeletionLedgerPruneCmd(), newDeletionLedgerApplyCmd())
	return cmd
}

func newDeletionLedgerInitCmd() *cobra.Command {
	var configPath, ledgerPath string
	cmd := &cobra.Command{Use: "init", Short: "Create an empty private Deletion receipt ledger before the first backup", Args: cobra.NoArgs}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&ledgerPath, "ledger", "", "new Deletion receipt ledger file, outside the journal directory")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		l, _, err := openLedgerFor(configPath, ledgerPath)
		if err != nil {
			return err
		}
		if err := l.Initialize(); err != nil {
			if errors.Is(err, os.ErrExist) {
				return errors.New("--ledger: file already exists; nothing changed")
			}
			return ledgerSettingError(err)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Initialized empty Deletion receipt ledger.")
		return nil
	}
	return cmd
}

func openLedgerFor(configPath, ledgerPath string) (*deletionledger.Ledger, string, error) {
	cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
	if err != nil {
		return nil, "", err
	}
	l, err := deletionledger.Open(ledgerPath, cfg.JournalPath)
	return l, cfg.JournalPath, err
}

func newDeletionLedgerShowCmd() *cobra.Command {
	var configPath, ledgerPath string
	cmd := &cobra.Command{Use: "show", Short: "List every Deletion receipt", Args: cobra.NoArgs}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&ledgerPath, "ledger", "", "Deletion receipt ledger file")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		l, _, err := openLedgerFor(configPath, ledgerPath)
		if err != nil {
			return err
		}
		receipts, err := l.Receipts()
		if err != nil {
			return err
		}
		for _, r := range receipts {
			fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", r.AccountID, formatMs(r.RecordedAtMs))
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%d receipt(s) in %s\n", len(receipts), l.Path())
		return nil
	}
	return cmd
}

func newDeletionLedgerPruneCmd() *cobra.Command {
	var configPath, ledgerPath string
	var days int
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove receipts older than every backup that could contain their Account",
		Args:  cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&ledgerPath, "ledger", "", "Deletion receipt ledger file")
	cmd.Flags().IntVar(&days, "retain-days", 0, fmt.Sprintf("keep receipts this many days (at least %d)", deletionledger.MinRetentionDays))
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		l, _, err := openLedgerFor(configPath, ledgerPath)
		if err != nil {
			return err
		}
		removed, err := l.Prune(days, nowMillis())
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Removed %d receipt(s) older than %d days from %s\n", removed, days, l.Path())
		return nil
	}
	return cmd
}

func newDeletionLedgerApplyCmd() *cobra.Command {
	var configPath, ledgerPath, restoredPath, currentPath string
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Prepare a restored journal copy: reapply every deletion and end every restored credential",
		Long: "Run against the restored copy, at its isolated path, while every server and journal writer " +
			"is stopped. In one transaction it erases every ledger Account again and retires passwords, " +
			"Browser sessions, Plugin credentials and pending Account actions. Only --current-journal " +
			"can establish an address for a fresh reset. Do not serve the copy if this check fails.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&ledgerPath, "ledger", "", "Deletion receipt ledger file")
	cmd.Flags().StringVar(&restoredPath, "journal", "", "the restored journal copy")
	cmd.Flags().StringVar(&currentPath, "current-journal", "", currentJournalHelp)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if restoredPath == "" {
			return errors.New("--journal naming the restored copy is required; nothing changed")
		}
		if _, err := os.Stat(restoredPath); err != nil {
			return fmt.Errorf("restored journal: %w; nothing changed", err)
		}
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return err
		}
		liveInfo, err := os.Stat(cfg.JournalPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("serving journal: %w; nothing changed", err)
		}
		if liveInfo != nil {
			restoredInfo, err := os.Stat(restoredPath)
			if err != nil {
				return fmt.Errorf("restored journal: %w; nothing changed", err)
			}
			if os.SameFile(liveInfo, restoredInfo) {
				return errors.New("--journal is the serving journal, not an isolated restored copy; nothing changed")
			}
		}
		// The live journal's directory is where backups are written; the
		// ledger must be outside it and outside the restored copy's too.
		l, err := deletionledger.Open(ledgerPath, cfg.JournalPath)
		if err != nil {
			return err
		}
		if _, err := deletionledger.Open(ledgerPath, restoredPath); err != nil {
			return err
		}
		if exists, err := l.Exists(); err != nil || !exists {
			return fmt.Errorf("deletion ledger %s does not exist; a restore needs the ledger (or its off-host copy); nothing changed", l.Path())
		}
		receipts, err := l.Receipts()
		if err != nil {
			return err
		}
		ids := make([]auth.UserID, 0, len(receipts))
		for _, r := range receipts {
			ids = append(ids, r.AccountID)
		}
		customers, err := resolveRestoreCustomers(cmd.Context(), ids)
		if err != nil {
			return fmt.Errorf("cannot verify Stripe Customers for restore: %w; do not promote this copy", err)
		}
		j, err := journal.Open(restoredPath)
		if err != nil {
			return err
		}
		defer j.Close()
		got, err := j.ReapplyDeletions(cmd.Context(), ids, customers, currentPath, nowMillis())
		if err != nil {
			return fmt.Errorf("%w\nDo not serve this copy", err)
		}
		if err := j.CheckRestoredCopy(cmd.Context()); err != nil {
			return fmt.Errorf("check restored journal: %w\nDo not serve this copy", err)
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Reapplied %d receipt(s): %d Account(s) erased again, %d already absent.\n", len(ids), got.Erased, got.AlreadyAbsent)
		fmt.Fprintf(out, "Ended every Browser session, Plugin credential and pending Account action of %d remaining Account(s).\n", got.Accounts)
		reportRestoreAccess(out, got)
		pending, err := j.BillingCancellationsPending(cmd.Context())
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Billing: %d Stripe cancellation(s) pending; flip web attempts them when it starts.\n", pending)
		fmt.Fprintln(out, "Verified. This copy may be promoted.")
		return nil
	}
	return cmd
}

func resolveRestoreCustomers(ctx context.Context, ids []auth.UserID) (map[auth.UserID]string, error) {
	customers := make(map[auth.UserID]string, len(ids))
	if len(ids) == 0 {
		return customers, nil
	}
	client, err := loadBillingClient(os.Getenv("FLIP_WEB_ORIGIN"))
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("FLIP_STRIPE_* is required to check receipt Accounts")
	}
	for _, id := range ids {
		customer, err := client.FindCustomer(ctx, string(id))
		if err != nil {
			return nil, fmt.Errorf("Account %s: %w", id, err)
		}
		customers[id] = customer
	}
	return customers, nil
}
