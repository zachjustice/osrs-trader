package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/errorreport"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// newWebCmd starts the web server. Issue #28 (T1) replaced the old blanket
// startup refusal with a centralized, default-deny route policy
// (internal/tradelog/web/policy.go); issue #29 (T2) is the first slice to
// give that policy a real credential to check; issues #30, #31 and #33 add
// sessions, owned offers, and protected page/Swagger navigation. This command
// now serves GET /api/tax-config, GET /api/auth/csrf,
// POST /api/auth/login, GET /api/me, POST /api/auth/logout, GET /api/sessions,
// DELETE /api/sessions/{id}, PUT /api/me/profile, POST /api/me/email,
// the public POST /api/auth/register,
// POST /api/auth/email/verification, POST /api/auth/email/verify and
// POST /api/auth/email/change-confirm, and -- to a caller whose
// Account is active and email-verified -- the owned Offer ledger:
// GET /api/offers, GET /api/last-buy/{item_id} and PUT /api/overrides/{uuid},
// and their Personal preferences, GET /api/preferences (issue #139).
// It also serves the approved data-free page shells and administrator-only
// Swagger. Every other route stays denied until its own owning slice lands
// (plans/userlogin/README.md).
//
// Deliberately absent, still: any --user flag. The ledger routes above read
// and write ONE Account's personal rows, and the Account they choose is the
// authenticated caller's, resolved per request from its Browser session --
// never a process-wide owner this command could be pointed at. Login, me,
// logout, and session listing/revocation are already what first make this
// command open journal.db, lazily, on their first request -- see
// tlweb.NewServer's doc comment; the ledger routes above are the first
// CALLER-SCOPED PERSONAL ledger routes, not the first to touch journal.db at
// all. In normal production mode there is still no startup-time open or
// local-file import. Issue #158 adds a background scheduler, but an
// ownerless one: each tick fetches the market once and publishes a shared
// Market Snapshot per tier (marketScorer), reading and writing no journal
// row, and POST /api/recommendations derives each caller's Recommendations
// from it.
//
// Every setting that used to be a flag (--host, --port, --user, the
// plugin's file paths) is gone. What replaces it is
// tlweb.LoadSecurityConfig, read entirely from FLIP_WEB_* environment
// variables rather than flags: flags are visible in a process listing, and
// the acceptance criteria this command implements require secret values to
// never appear in command output. LoadSecurityConfig fails closed --
// before this command opens anything or binds a port -- on any missing or
// malformed setting, and does so identically whether FLIP_WEB_ADDR names a
// loopback address or a public one. There is no unauthenticated mode: the
// retired FLIP_WEB_LOCAL_USER_ID is refused by LoadSecurityConfig, not ignored.
//
// Account lifecycle mail (issue #75) reads its own FLIP_MAIL_* variables
// through mail.LoadOptionalConfig, which is optional at startup and
// mandatory per route: setting none of them starts normally and answers the
// email-dependent routes 503 after saying so on stdout, while setting only
// some of them fails closed here like any other malformed setting.
// FLIP_ERROR_REPORTING_* (ADR 0014) is optional the same way.
func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "Start the flip web server",
		Long: "Start the flip web server.\n\n" +
			"Serves the public and Browser authentication surface (tax config, CSRF, " +
			"login, identity, logout, session listing and revocation) plus the signed-in " +
			"Account's own profile and email-address change, and its offer ledger: its " +
			"offers, its last buy prices, and its " +
			"flip-classification overrides, its Personal preferences and Recommendations, " +
			"protected page shells, and administrator-only Swagger. A background scheduler " +
			"refreshes the shared market snapshots Recommendations are derived from. " +
			"Every other route is denied until its own " +
			"owning feature lands. Personal routes serve the authenticated caller's " +
			"Account only, so this command takes no --user. Configured entirely through " +
			"FLIP_WEB_* environment variables -- see docs/architecture.md. " +
			"Account lifecycle mail is configured separately through FLIP_MAIL_*; " +
			"setting none of those variables starts normally and answers the " +
			"email-dependent routes 503. " +
			"Reads and writes the shared journal.db at its default location.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWeb(cmd)
		},
	}
}

func runWeb(cmd *cobra.Command) error {
	secCfg, err := tlweb.LoadSecurityConfig(os.Getenv)
	if err != nil {
		return err
	}
	if err := tlweb.CheckRecoveryKeyLocation(secCfg, journal.DefaultJournalPath); err != nil {
		return err
	}

	// Mail is optional at startup and mandatory per route: a deployment
	// that sets no FLIP_MAIL_* variable at all runs normally and answers
	// 503 on the Account lifecycle routes that must prove something through
	// email (api.md step 04), while one that sets SOME of them fails closed
	// here like every other malformed deployment setting.
	mailCfg, mailConfigured, err := mail.LoadOptionalConfig(os.Getenv)
	if err != nil {
		return err
	}
	var mailService mail.Service
	if mailConfigured {
		if mailService, err = mail.NewService(mailCfg); err != nil {
			return err
		}
	}

	// Browser error reporting follows mail's rule: none of its variables
	// means no hosted reporting, and a partial setting fails closed here.
	reportCfg, reportConfigured, err := errorreport.LoadOptionalConfig(os.Getenv)
	if err != nil {
		return err
	}
	billingCfg, billingConfigured, err := billing.LoadOptionalConfig(os.Getenv)
	if err != nil {
		return err
	}
	var billingClient *billing.Client
	if billingConfigured {
		apiBase := os.Getenv("FLIP_STRIPE_API_BASE")
		if apiBase != "" {
			u, err := url.Parse(apiBase)
			if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") ||
				(u.Scheme != "http" && u.Scheme != "https") || len(billingCfg.SecretKey) < 7 || billingCfg.SecretKey[:7] != "sk_test" {
				return fmt.Errorf("FLIP_STRIPE_API_BASE is only available with a test key and a loopback fake")
			}
		}
		billingClient = billing.NewClient(billingCfg, apiBase)
	}

	// The resolved operator configuration supplies the trade-horizon tiers
	// GET /api/preferences offers and the scheduler scores, and the Personal
	// preferences template new Accounts copy. A configuration that cannot
	// seed a valid record fails closed here, before any port is bound,
	// rather than at the first registration.
	cfg, err := resolveConfigOnly("")
	if err != nil {
		return err
	}
	if _, err := preferences.Template(cfg); err != nil {
		return err
	}

	sha := gitSHA()
	var reports tlweb.ErrorReports
	if reportConfigured {
		release := sha
		if release == "(unknown)" {
			release = ""
		}
		relay := errorreport.NewRelay(reportCfg, errorreport.Site{Origin: secCfg.Origin, Release: release}, log.Default())
		defer relay.Close()
		reports = relay
	}

	srv := tlweb.NewServer(tlweb.Config{
		GitSHA:         sha,
		ErrorReports:   reports,
		Security:       secCfg,
		Mail:           mailService,
		Billing:        billingClient,
		JournalPath:    journal.DefaultJournalPath,
		Cfg:            cfg,
		Market:         &marketScorer{cfg: cfg},
		MarketInterval: marketTickSeam(),
	})
	defer srv.Close()

	httpServer := &http.Server{
		Addr:      secCfg.Addr,
		Handler:   srv.SecureHandler(),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The scheduler publishes shared Market Snapshots and nothing else: it
	// reads and writes no journal row, so it needs no owner.
	stopScheduler := srv.StartScheduler(ctx)
	defer stopScheduler()
	stopBilling := srv.StartBillingReconciler(ctx)
	defer stopBilling()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	if !mailConfigured {
		fmt.Fprintln(cmd.OutOrStdout(),
			"Mail delivery is not configured (FLIP_MAIL_*); Account email routes answer 503.")
	}
	if !reportConfigured {
		fmt.Fprintln(cmd.OutOrStdout(),
			"Browser error reporting is not configured (FLIP_ERROR_REPORTING_*); page failures are not reported.")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Serving on %s\n", secCfg.Addr)
	err = httpServer.ListenAndServeTLS(secCfg.TLSCertFile, secCfg.TLSKeyFile)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// marketTickSeam reads FLIP_MARKET_TICK_SECONDS, a hermetic e2e seam like
// FLIP_NOW and FLIP_API_BASE rather than a configuration option: a positive
// whole number of seconds replaces the production scheduler's tick cadence
// (and with it the Snapshot freshness limit), so a black-box test can watch
// a real tick happen. Unset, empty or malformed is zero -- the default
// cadence -- because a test seam must never be why a production run fails.
func marketTickSeam() time.Duration {
	n, err := strconv.Atoi(os.Getenv("FLIP_MARKET_TICK_SECONDS"))
	if err != nil || n < 1 {
		return 0
	}
	return time.Duration(n) * time.Second
}
