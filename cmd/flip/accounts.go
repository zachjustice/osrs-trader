package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// ExitAlreadyBootstrapped is the exit status `flip accounts bootstrap` uses
// when the journal already has its initial administrator, so a retrying
// script can tell "someone else already won, nothing changed" apart from a
// generic failure (1) without parsing the message. See main.go's exitCodeFor.
const ExitAlreadyBootstrapped = 3

// jsonAccount is one `flip accounts list --json` entry: exactly user_id,
// email, display_name, status, and role -- see internal/journal's User type
// for why nothing else from `users` (and nothing at all from
// password_credentials/security_events) is exposed here.
type jsonAccount struct {
	UserID      string `json:"user_id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
}

// jsonAccountsOut is `flip accounts list --json`'s top-level shape:
// {"users":[...]}.
type jsonAccountsOut struct {
	Users []jsonAccount `json:"users"`
}

// newAccountsCmd is the operator-only account administration group. It is
// deliberately CLI-only: there is no HTTP surface for creating the first
// administrator, because the whole point of a controlled bootstrap is that
// it requires filesystem access to the journal, not a network request.
func newAccountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "accounts",
		Short: "Operator-only account administration",
	}
	cmd.AddCommand(newAccountsBootstrapCmd())
	cmd.AddCommand(newAccountsListCmd())
	cmd.AddCommand(newAccountsMigrateOwnerCmd())
	return cmd
}

// newAccountsMigrateOwnerCmd is the one-time conversion of a
// proof-of-concept journal into the Account-owned schema, in its three modes:
// preview (`--dry-run`), execute (no mode flag), and finish an interrupted
// attempt's report (`--finish-report`).
//
// Execution is deliberately not guarded by a confirmation prompt. Its
// preconditions are the guard: an explicit existing Account, an explicit new
// backup path, exclusive maintenance access, and a source that revalidates
// clean under that access. A prompt would add friction without adding a check.
func newAccountsMigrateOwnerCmd() *cobra.Command {
	var configPath, rawUserID, backupPath string
	var dryRun, finishReport bool
	cmd := &cobra.Command{
		Use:   "migrate-owner",
		Short: "Assign a proof-of-concept journal's records to one Account",
		Long: `Assign a proof-of-concept journal's records to one Account.

Run the journal's owning services down first: the conversion takes exclusive
maintenance access and refuses to start while another ` + "`flip`" + ` command or
` + "`flip web`" + ` server holds the file.

    flip accounts migrate-owner --user <id> --backup <path> --dry-run
    flip accounts migrate-owner --user <id> --backup <path>

The dry-run creates nothing and changes nothing. Execution creates a verified
SQLite backup and an external JSON conversion report beside it, then converts
every legacy personal table into the owned schema in one transaction. A
failure before commit leaves the complete legacy journal; the report records
whether an attempt was rolled back or committed.

If a run is interrupted between committing and finishing its report, finish
the report from the durable evidence rather than rerunning the conversion:

    flip accounts migrate-owner --backup <path> --finish-report

Retain the verified backup. It is the only complete copy of the legacy
journal the conversion replaced.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dryRun && finishReport {
				return errors.New("flip accounts migrate-owner: --dry-run and --finish-report are separate modes; pass one")
			}
			if strings.TrimSpace(backupPath) == "" {
				return errors.New("--backup is required and must name a new recovery artifact")
			}
			if finishReport {
				return finishOwnerMigrationReport(cmd, rawUserID, backupPath)
			}
			userID, err := requireAccountID(rawUserID)
			if err != nil {
				return err
			}
			cfg, err := resolveConfigOnly(configPath)
			if err != nil {
				return err
			}
			if dryRun {
				preflight, err := journal.PreflightOwnerMigration(cmd.Context(), cfg.JournalPath, backupPath, userID)
				if err != nil {
					return err
				}
				fmt.Fprint(cmd.OutOrStdout(), journal.FormatOwnerMigrationPreflight(preflight))
				if !preflight.Ready() {
					return fmt.Errorf("ownership migration preflight is blocked by %d condition(s); repair a copy and rerun --dry-run", len(preflight.Blockers))
				}
				return nil
			}
			return executeOwnerMigration(cmd, cfg.JournalPath, backupPath, userID)
		},
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&rawUserID, "user", "", "Existing Account UUID that will own every legacy personal row")
	cmd.Flags().StringVar(&backupPath, "backup", "", "New path for the consistent pre-conversion SQLite backup")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and preview without creating or changing any file")
	cmd.Flags().BoolVar(&finishReport, "finish-report", false, "Finish an interrupted attempt's report from its durable evidence; converts nothing")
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

// executeOwnerMigration runs the real conversion and prints its report.
//
// A blocked revalidation prints the same operator report a `--dry-run` would
// have produced: the operator's next step is to repair a copy against those
// exact blockers, so hiding them behind a summary would cost them a rerun.
func executeOwnerMigration(cmd *cobra.Command, journalPath, backupPath string, userID auth.UserID) error {
	execution, err := journal.ExecuteOwnerMigration(cmd.Context(), journalPath, backupPath, userID, nowMS())
	if execution != nil {
		fmt.Fprint(cmd.OutOrStdout(), journal.FormatOwnerMigrationExecution(execution))
	}
	if err != nil {
		var blocked *journal.OwnerMigrationBlockedError
		if errors.As(err, &blocked) {
			fmt.Fprint(cmd.OutOrStdout(), journal.FormatOwnerMigrationPreflight(blocked.Preflight))
		}
		return err
	}
	return nil
}

// finishOwnerMigrationReport completes an interrupted attempt's report. It
// reads the source journal's schema version and the prepared evidence; it
// never converts, restores, or reruns anything.
func finishOwnerMigrationReport(cmd *cobra.Command, rawUserID, backupPath string) error {
	var userID auth.UserID
	if strings.TrimSpace(rawUserID) != "" {
		parsed, err := requireAccountID(rawUserID)
		if err != nil {
			return err
		}
		userID = parsed
	}
	report, reportPath, err := journal.FinishOwnerMigrationReport(cmd.Context(), backupPath, userID, nowMS())
	if report != nil {
		fmt.Fprint(cmd.OutOrStdout(), journal.FormatOwnerMigrationReportStatus(report, reportPath))
	}
	return err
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
			fmt.Printf("%s  %-30s %-20s %-11s %s\n", u.UserID, u.Email, u.DisplayName, u.Status, u.Role)
		}
		return nil
	}

	return cmd
}

// bootstrapOutput is the command's entire success output: the created user
// id and the setup status, and nothing else. No password, hash, salt,
// encoded credential, or security metadata has any field to arrive in --
// the shape is closed on purpose, and e2e asserts it stays that way.
type bootstrapOutput struct {
	UserID      string `json:"user_id"`
	SetupStatus string `json:"setup_status"`
}

func newAccountsBootstrapCmd() *cobra.Command {
	var (
		configPath    string
		email         string
		displayName   string
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Create this journal's one initial administrator",
		Long: `Create this journal's one initial administrator.

The new account has the admin role, pending status, and no verified email.
It is created together with its password credential, an audit event, and the
setup-completion marker, in a single transaction: either all four exist
afterwards or none do. Running this against a journal that already has an
initial administrator changes nothing and exits ` + fmt.Sprint(ExitAlreadyBootstrapped) + `.

The password is read from standard input only (--password-stdin), never from
a command argument, so it cannot be captured by a process listing or a shell
history file. Pipe it in:

    printf '%s' "$PASSWORD" | flip accounts bootstrap \
        --email operator@example.com --display-name Operator --password-stdin

When standard input is an attached terminal, the command prompts and reads
the line with terminal echo disabled, so the password is not left in
scrollback. When it is a pipe, exactly one trailing newline (with an
optional preceding carriage return) is stripped; every other byte is the
password verbatim.

Bootstrap is a SETUP step, not part of normal startup: it opens the journal
through the same versioned-migration path every command uses, which is what
lets it add the identity tables to an existing proof-of-concept journal. That
is a one-time setup affordance, not a promise that the runtime keeps reading
old schemas.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !passwordStdin {
				return errors.New("flip accounts bootstrap: --password-stdin is required; the password is never read from a command argument")
			}
			password, err := readPassword(cmd.InOrStdin(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			cfg, err := resolveConfigOnly(configPath)
			if err != nil {
				return err
			}
			j, err := journal.Open(cfg.JournalPath)
			if err != nil {
				return err
			}
			defer j.Close()

			res, err := j.Accounts().Bootstrap(context.Background(), accounts.BootstrapRequest{
				Email:       email,
				DisplayName: displayName,
				Password:    password,
				NowMS:       nowMS(),
			})
			if err != nil {
				if errors.Is(err, accounts.ErrAlreadyBootstrapped) {
					return &exitCodeError{err: err, code: ExitAlreadyBootstrapped}
				}
				return err
			}
			out, err := json.Marshal(bootstrapOutput{
				UserID:      string(res.UserID),
				SetupStatus: res.SetupStatus,
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return nil
		},
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&email, "email", "", "Login email address for the initial administrator")
	cmd.Flags().StringVar(&displayName, "display-name", "", "Display label for the initial administrator (not a username; not unique)")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Read the password from standard input (required)")
	return cmd
}

// readPassword reads the password from standard input, bounded by
// auth.MaxPasswordBytes so a runaway or hostile pipe cannot make the process
// allocate without limit. It is never read from a command argument, so it
// cannot be captured by a process listing or a shell history file.
//
// An attached terminal gets the no-echo path: term.ReadPassword puts the
// terminal into raw mode for the read, so a typed password is not echoed
// into scrollback where the next person at the machine can read it. The
// prompt goes to stderr, leaving stdout for the command's one line of
// machine-readable output.
//
// A pipe gets the plain path, where exactly one trailing "\n" -- and a "\r"
// immediately before it -- is stripped, because a line delimiter is how a
// terminal or a `printf`/`echo` pipe ends the value, not part of the value.
// Nothing else is trimmed, case-folded or otherwise rewritten: internal/auth's
// contract is that password bytes are used as given, so a password whose real
// content is " hunter2 " keeps its spaces.
func readPassword(in io.Reader, prompt io.Writer) ([]byte, error) {
	if fd, ok := terminalFD(in); ok {
		fmt.Fprint(prompt, "Password: ")
		password, err := term.ReadPassword(fd)
		fmt.Fprintln(prompt)
		if err != nil {
			return nil, errors.New("flip accounts bootstrap: could not read the password from the terminal")
		}
		return boundPassword(password)
	}
	// One byte past the bound, so an over-long password is DETECTED rather
	// than silently truncated into a different (working) password.
	password, err := io.ReadAll(io.LimitReader(in, auth.MaxPasswordBytes+1))
	if err != nil {
		return nil, errors.New("flip accounts bootstrap: could not read the password from standard input")
	}
	// The "\r" is only a delimiter when a "\n" actually followed it. Trimming
	// the two independently would eat a real trailing carriage return from a
	// password that never had a line ending at all, silently storing a
	// credential that is not the one the operator supplied.
	if body, ok := bytes.CutSuffix(password, []byte("\n")); ok {
		password = bytes.TrimSuffix(body, []byte("\r"))
	}
	return boundPassword(password)
}

// terminalFD reports the file descriptor behind in when in is an actual
// terminal. Anything that is not an *os.File -- a pipe, a bytes.Reader, a
// test's in-memory buffer -- is by definition not one.
func terminalFD(in io.Reader) (int, bool) {
	f, ok := in.(*os.File)
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	return fd, term.IsTerminal(fd)
}

// boundPassword applies the two rules that hold however the password arrived:
// it must be present, and it must fit auth's input bound.
func boundPassword(password []byte) ([]byte, error) {
	if len(password) > auth.MaxPasswordBytes {
		return nil, fmt.Errorf("flip accounts bootstrap: the password exceeds the %d byte maximum", auth.MaxPasswordBytes)
	}
	if len(password) == 0 {
		return nil, errors.New("flip accounts bootstrap: standard input supplied an empty password")
	}
	return password, nil
}

// nowMS is the wall clock in Unix milliseconds, through internal/clock's
// FLIP_NOW seam so the e2e suite can assert on the stamped timestamps.
func nowMS() int64 {
	return int64(math.Round(clock.Now() * 1000))
}
