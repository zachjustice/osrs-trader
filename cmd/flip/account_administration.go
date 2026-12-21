package main

import (
	"errors"
	"fmt"
	"os/user"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func newAccountsAdministerCmd() *cobra.Command {
	var path, rawUser, reason, confirm, eventID string
	cmd := &cobra.Command{
		Use:   "administer <disable|enable|revoke|cleanup>",
		Short: "Preview or apply local Account administration",
		Long:  "Preview by default. Before applying a change, stop all journal writers and back up the journal. See docs/account-administration.md.",
		Args:  cobra.ExactArgs(1),
	}
	cmd.Flags().StringVar(&path, "journal", "", "existing journal file")
	cmd.Flags().StringVar(&rawUser, "user", "", "Account UUID (omit for cleanup)")
	cmd.Flags().StringVar(&reason, "reason", "", "audit reason, 1–500 characters, without personal data or credentials")
	cmd.Flags().StringVar(&confirm, "confirm", "", "repeat the Account UUID or cleanup to apply")
	cmd.Flags().StringVar(&eventID, "event-id", "", "fresh audit UUID saved before applying")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if path == "" {
			return errors.New("--journal is required")
		}
		request := journal.AdministrationRequest{Action: journal.AdministrationAction(args[0]), Reason: strings.TrimSpace(reason)}
		wantConfirm := "cleanup"
		if request.Action == journal.AdminCleanup {
			if cmd.Flags().Changed("user") {
				return errors.New("cleanup takes no --user")
			}
		} else {
			id, err := requireAccountID(rawUser)
			if err != nil {
				return err
			}
			request.UserID = id
			wantConfirm = string(id)
		}
		var result journal.AdministrationResult
		var err error
		apply := cmd.Flags().Changed("confirm")
		if apply {
			if confirm != wantConfirm {
				return errors.New("--confirm must repeat the Account UUID or cleanup")
			}
			id, parseErr := uuid.Parse(eventID)
			if parseErr != nil || id == uuid.Nil || id.String() != eventID {
				return errors.New("--event-id requires a fresh audit UUID")
			}
			operator, lookupErr := user.Current()
			if lookupErr != nil {
				return lookupErr
			}
			result, err = request.Apply(cmd.Context(), path, operator.Username, id, nowMillis())
		} else {
			if cmd.Flags().Changed("event-id") {
				return errors.New("--event-id requires --confirm")
			}
			result, err = request.Preview(cmd.Context(), path, nowMillis())
		}
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if apply {
			fmt.Fprintln(out, "Committed audit event:", eventID)
		} else {
			fmt.Fprintln(out, "Preview. Nothing has changed.")
		}
		fmt.Fprintf(out, "%s in %q for %q\n", request.Action, path, request.Reason)
		if request.Action == journal.AdminCleanup {
			fmt.Fprintln(out, "Cleanup parent rows:", result.Cleanup)
		} else {
			fmt.Fprintf(out, "Account %s %q (%s) %s -> %s\n", request.UserID, result.Email, result.Role, result.Before, result.After)
		}
		return nil
	}
	return cmd
}
