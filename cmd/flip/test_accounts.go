package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// Test Accounts are an operator's load and QA identities on a real deployment
// (internal/journal test_accounts.go). The command runs beside flip web,
// since it writes what registration writes. Credentials go to stdout only, so
// `ssh host 'flip accounts create-test ...' > creds.json` never leaves a
// secret on the host's disk. Addresses are on example.com, which is reserved,
// so a password reset for one cannot reach anyone.

// maxTestAccounts keeps the two-digit address numbering and stops a mistyped
// --count from filling a production journal.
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
		Short: "Create or rotate paid test Accounts and print their credentials",
		Long: "Provisions flip-test-01@example.com through flip-test-NN@example.com as verified test " +
			"Accounts with one purchased Character slot and no Stripe customer. A rerun gives each " +
			"existing test Account a new password and signs it out everywhere. Prints " +
			`{"accounts":[{"user_id","email","password"}]} on stdout and a summary on stderr. ` +
			"Safe to run while flip web is running. See docs/account-administration.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().IntVar(&count, "count", 0, fmt.Sprintf("test Accounts to provision, 1-%d", maxTestAccounts))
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

		out := jsonTestAccountsOut{Accounts: make([]jsonTestAccount, 0, count)}
		created := 0
		for i := 1; i <= count; i++ {
			email := fmt.Sprintf("flip-test-%02d@example.com", i)
			password, err := newTestAccountPassword()
			if err != nil {
				return err
			}
			valid, err := accounts.ValidateRegistration(accounts.RegistrationRequest{
				Email: email, Password: password, DisplayName: fmt.Sprintf("Test %02d", i),
			})
			if err != nil {
				return err
			}
			write, err := valid.Prepare(nowMillis())
			if err != nil {
				return err
			}
			got, err := j.Accounts().ProvisionTestAccount(cmd.Context(), write)
			if err != nil {
				// Earlier Accounts already hold passwords this run never
				// printed; a rerun rotates them again.
				return fmt.Errorf("%s: %w; rerun to print usable credentials", email, err)
			}
			if got.Created {
				created++
			}
			out.Accounts = append(out.Accounts, jsonTestAccount{UserID: string(got.UserID), Email: email, Password: password})
		}
		printJSON(out)
		fmt.Fprintf(cmd.ErrOrStderr(), "%d test Accounts created, %d rotated; credentials are on stdout.\n",
			created, count-created)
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
