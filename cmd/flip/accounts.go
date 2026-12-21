package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// jsonAccount is one `flip accounts list --json` entry: exactly user_id,
// email, display_name, status, role, and live_mode (false for a test Account)
// -- see internal/journal's User type for why nothing else from `users` (and
// nothing at all from password_credentials/security_events) is exposed here.
type jsonAccount struct {
	UserID      string `json:"user_id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
	LiveMode    bool   `json:"live_mode"`
}

// jsonAccountsOut is `flip accounts list --json`'s top-level shape:
// {"users":[...]}.
type jsonAccountsOut struct {
	Users []jsonAccount `json:"users"`
}

// newAccountsCmd is the operator-only account administration group. It is
// deliberately CLI-only: listing every Account needs filesystem access to the
// journal, not a network request.
func newAccountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "accounts",
		Short: "Operator-only account administration",
	}
	cmd.AddCommand(newAccountsListCmd(), newAccountsAdministerCmd(), newAccountsCreateTestCmd(), newAccountsDeleteCmd(), newDeletionLedgerCmd(), newAccountsRestoreCheckCmd())
	return cmd
}

// requireAccountID keeps "you did not name an owner" and "that is not an
// Account id" as two different sentences, because they need two different
// fixes.
func requireAccountID(raw string) (auth.UserID, error) {
	userID, err := auth.ParseUserID(raw)
	if err != nil {
		var invalid *auth.InvalidUserIDError
		if errors.As(err, &invalid) && invalid.Reason == auth.InvalidUserIDReasonEmpty {
			return "", errors.New("--user is required; list Accounts with `flip accounts list` and pass an existing id")
		}
		return "", errors.New("--user is not a valid Account UUID; list Accounts with `flip accounts list`")
	}
	return userID, nil
}

func newAccountsListCmd() *cobra.Command {
	var configPath string
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List every account, any status/role, for selecting an explicit owner",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, `Print {"users":[...]} instead of the report`)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		j, err := journal.Open(cfg.JournalPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer j.Close()

		users, err := j.Accounts().AllUsers()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		out := jsonAccountsOut{Users: make([]jsonAccount, 0, len(users))}
		for _, u := range users {
			out.Users = append(out.Users, jsonAccount{
				UserID:      string(u.UserID),
				Email:       u.Email,
				DisplayName: u.DisplayName,
				Status:      string(u.Status),
				Role:        string(u.Role),
				LiveMode:    u.LiveMode,
			})
		}

		if jsonOutput {
			printJSON(out)
			return nil
		}

		if len(out.Users) == 0 {
			fmt.Println("No accounts.")
			return nil
		}
		for _, u := range out.Users {
			mode := "live"
			if !u.LiveMode {
				mode = "test"
			}
			fmt.Printf("%s  %-30s %-20s %-11s %-5s %s\n", u.UserID, u.Email, u.DisplayName, u.Status, u.Role, mode)
		}
		return nil
	}

	return cmd
}
