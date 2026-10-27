package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// Test Accounts are an operator's load and QA identities on a real deployment
// (internal/journal test_accounts.go). The command runs beside flip web,
// since it writes what registration writes. Credentials go to stdout only, so
// `ssh host 'flip accounts create-test ...' > creds.json` never leaves a
// secret on the host's disk. A run's changes commit in one transaction, so a
// failure prints nothing and leaves every earlier credential working.

// maxTestAccounts stops a mistyped --count from filling a production journal.
const maxTestAccounts = 99

// jsonTestAccount is one `flip accounts create-test` entry.
type jsonTestAccount struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type jsonTestAccountsOut struct {
	Accounts []jsonTestAccount `json:"accounts"`
}

func newAccountsCreateTestCmd() *cobra.Command {
	var configPath string
	var count int
	cmd := &cobra.Command{
		Use:   "create-test",
		Short: "Create or rotate paid Test Accounts and print their credentials",
		Long: "Gives every active Test Account a new password and signs it out everywhere, then creates " +
			"Test Accounts at random flip-test-*@example.com addresses until --count are active. Each holds " +
			"one granted Character slot and no Stripe customer. Prints all of them, oldest first, as " +
			`{"accounts":[{"user_id","email","password"}]} on stdout and a summary on stderr. ` +
			"On any error nothing changes. Safe to run while flip web is running. " +
			"See docs/account-administration.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().IntVar(&count, "count", 0, fmt.Sprintf("active Test Accounts to have, 1-%d", maxTestAccounts))
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if count < 1 || count > maxTestAccounts {
			return fmt.Errorf("--count must be between 1 and %d", maxTestAccounts)
		}
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return err
		}
		j, err := journal.Open(cfg.JournalPath, journal.WithOperatorConfig(cfg))
		if err != nil {
			return err
		}
		defer j.Close()

		active, err := j.Accounts().ActiveTestAccounts(cmd.Context())
		if err != nil {
			return fmt.Errorf("%w; nothing changed", err)
		}
		passwords := make([]string, max(count, active))
		hashes := make([]auth.EncodedHash, len(passwords))
		for i := range passwords {
			if passwords[i], err = newTestAccountPassword(); err != nil {
				return fmt.Errorf("%w; nothing changed", err)
			}
			if hashes[i], err = auth.HashPassword([]byte(passwords[i])); err != nil {
				return fmt.Errorf("hash a Test Account password: %w; nothing changed", err)
			}
		}
		provisioned, err := j.Accounts().ProvisionTestAccounts(cmd.Context(), count, hashes, nowMillis())
		if err != nil {
			return fmt.Errorf("%w; nothing changed", err)
		}

		out := jsonTestAccountsOut{Accounts: make([]jsonTestAccount, len(provisioned))}
		created := 0
		for i, got := range provisioned {
			if got.Created {
				created++
			}
			out.Accounts[i] = jsonTestAccount{UserID: string(got.UserID), Email: got.Email, Password: passwords[i]}
		}
		printJSON(out)
		fmt.Fprintf(cmd.ErrOrStderr(), "%d Test Accounts created, %d rotated; credentials are on stdout.\n",
			created, len(provisioned)-created)
		return nil
	}
	return cmd
}

// newTestAccountPassword is 32 URL-safe characters from 192 random bits.
func newTestAccountPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate test Account password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
