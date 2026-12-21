package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/errorreport"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
	tlweb "github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/web"
)

// newWebCmd starts the web server. Every route is classified by the
// default-deny policy in internal/tradelog/web/policy.go.
//
// There is no --user flag: a personal route reads and writes the
// authenticated caller's Account, resolved per request, never a
// process-wide owner this command could be pointed at. journal.db opens
// at startup so GET /health can report it, and retries on the next request
// that needs it if that fails (see tlweb.NewServer); nothing imports a local
// file. It scores no market and opens no market.db (ADR 0021): flip scorer
// publishes each ownerless generation into FLIP_GENERATION_DIR, flip web
// installs it (tlweb.StartGenerationLoader), and POST /api/recommendations
// derives each caller's Recommendations from its Market Snapshots. Only an
// on-demand Quote fetches and scores, one item at a time.
//
// Settings come from FLIP_WEB_* environment variables through
// tlweb.LoadSecurityConfig rather than flags, because flags are visible in a
// process listing and secret values must never appear in command output.
// LoadSecurityConfig fails closed -- before this command opens anything or
// binds a port -- on any missing or malformed setting, and does so identically
// whether FLIP_WEB_ADDR names a loopback address or a public one. There is no
// unauthenticated mode: the retired FLIP_WEB_LOCAL_USER_ID is refused by
// LoadSecurityConfig, not ignored.
//
// Account lifecycle mail reads its own FLIP_MAIL_* variables
// through mail.LoadOptionalConfig, which is optional at startup and
// mandatory per route: setting none of them starts normally and answers the
// email-dependent routes 503 after saying so on stdout, while setting only
// some of them fails closed here like any other malformed setting.
// FLIP_ERROR_REPORTING_* (ADR 0014) is optional the same way.
func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "Start the Quality Flipping Algorithm (QFA) web server",
		Long: "Start the Quality Flipping Algorithm (QFA) web server.\n\n" +
			"Serves the public and Browser authentication surface (tax config, CSRF, " +
			"login, identity, logout, session listing and revocation) plus the signed-in " +
			"Account's own profile and email-address change, and its offer ledger: its " +
			"offers, its last buy prices, and its " +
			"flip-classification overrides, its Recommendations, " +
			"protected page shells, and administrator-only Swagger. Recommendations are derived " +
			"from the market generations flip scorer publishes into FLIP_GENERATION_DIR " +
			"(default " + defaultGenerationDir + "); flip web loads the newest at startup and " +
			"installs each replacement within seconds, and scores no market itself. " +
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
	// email, while one that sets SOME of them fails closed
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
	billingClient, err := loadBillingClient(secCfg.Origin)
	if err != nil {
		return err
	}

	// The market scorer builds Snapshots for the configured tiers.
	cfg, err := resolveConfigOnly("")
	if err != nil {
		return err
	}

	// Live filters must narrow the shared admission profile.
	if !(cfg.MinNetMargin >= 0 && cfg.MinNetMargin <= 1) {
		return fmt.Errorf("min_net_margin must be between 0 and 1")
	}
	if cfg.MinProfitPerSlot < 0 {
		return fmt.Errorf("min_profit_per_slot must be nonnegative")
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
		GenerationDir:  generationDir(),
		MarketInterval: marketTickSeam(),
		// FLIP_LOG_WORK_ADMISSIONS is a hermetic e2e seam like
		// FLIP_MARKET_TICK_SECONDS: "1" logs each request's work admission,
		// so a black-box test can tell a request flip web has read from one
		// still on the wire. Anything else leaves it off.
		LogWorkAdmissions: os.Getenv("FLIP_LOG_WORK_ADMISSIONS") == "1",
	})
	defer srv.Close()
	// Opening now gives GET /health a pool to read from the first probe; a
	// failure is not fatal, because the routes that need no journal keep
	// serving and the next request that needs it retries.
	if err := srv.OpenJournal(); err != nil {
		log.Printf("flip web: open journal: %v", err)
	}

	// Go's default groups give Caddy's upstream hop hybrid X25519MLKEM768
	// key agreement (docs/deployment.md, The loopback certificate); setting
	// CurvePreferences would drop it.
	httpServer := &http.Server{
		Addr:         secCfg.Addr,
		Handler:      srv.SecureHandler(),
		TLSConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
		WriteTimeout: tlweb.ResponseWriteTimeout,
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The loader installs shared Market Snapshots and nothing else: it reads
	// and writes no journal row, so it needs no owner. It loads the current
	// generation before returning, so the first request after a restart is
	// answered from it.
	stopLoader := srv.StartGenerationLoader(ctx)
	defer stopLoader()
	stopBilling := srv.StartBillingReconciler(ctx)
	defer stopBilling()

	if !mailConfigured {
		fmt.Fprintln(cmd.OutOrStdout(),
			"Mail delivery is not configured (FLIP_MAIL_*); Account email routes answer 503.")
	}
	if !reportConfigured {
		fmt.Fprintln(cmd.OutOrStdout(),
			"Browser error reporting is not configured (FLIP_ERROR_REPORTING_*); page failures are not reported.")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Serving on %s\n", secCfg.Addr)
	served := make(chan error, 1)
	go func() { served <- httpServer.ListenAndServeTLS(secCfg.TLSCertFile, secCfg.TLSKeyFile) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	// Serve returns as soon as Shutdown closes the listener, so the drain is
	// awaited here: returning earlier would close the journal and the Quote
	// evaluations under the requests still being answered. Every request the
	// server accepted gets its whole answer (docs/deployment.md, What a
	// deploy guarantees to requests).
	shutdownCtx, cancel := context.WithTimeout(context.Background(), tlweb.ShutdownDrain)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("flip web: shutdown: %v", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// marketTickSeam reads FLIP_MARKET_TICK_SECONDS, a hermetic e2e seam like
// FLIP_NOW and FLIP_API_BASE rather than a configuration option: a positive
// whole number of seconds replaces the scorer's cycle cadence and, in flip
// web, the Snapshot freshness limit, so a black-box test can watch a real
// cycle happen. Both processes must be given the same value. Unset, empty or malformed is zero -- the default
// cadence -- because a test seam must never be why a production run fails.
func marketTickSeam() time.Duration {
	n, err := strconv.Atoi(os.Getenv("FLIP_MARKET_TICK_SECONDS"))
	if err != nil || n < 1 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// loadBillingClient is the deployment's Stripe client from FLIP_STRIPE_*, or
// nil when billing is not configured. origin decides which key mode is
// allowed (tlweb.IsLoopbackOrigin), so a command acting for the deployment
// must pass the same FLIP_WEB_ORIGIN flip web runs with.
func loadBillingClient(origin string) (*billing.Client, error) {
	billingCfg, billingConfigured, err := billing.LoadOptionalConfig(os.Getenv, tlweb.IsLoopbackOrigin(origin))
	if err != nil || !billingConfigured {
		return nil, err
	}
	apiBase := os.Getenv("FLIP_STRIPE_API_BASE")
	if err := billing.ValidateAPIBase(billingCfg, apiBase); err != nil {
		return nil, err
	}
	return billing.NewClient(billingCfg, apiBase), nil
}
