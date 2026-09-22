package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/journal"
	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// newWebCmd starts the web server. Issue #28 (T1) replaced the old blanket
// startup refusal with a centralized, default-deny route policy
// (internal/tradelog/web/policy.go); issue #29 (T2) is the first slice to
// give that policy a real credential to check; issues #30, #31 and #33 add
// sessions, owned offers, and protected page/Swagger navigation. This command
// now serves GET /api/tax-config, GET /api/auth/csrf,
// POST /api/auth/login, GET /api/me, POST /api/auth/logout, GET /api/sessions,
// DELETE /api/sessions/{id}, and -- to a caller whose Account is active and
// email-verified -- the owned Offer ledger: GET /api/offers,
// GET /api/last-buy/{item_id} and PUT /api/overrides/{uuid}. It also serves
// the approved data-free page shells and administrator-only Swagger. Every
// other route stays denied until its own owning slice lands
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
// all. In normal production mode there is still no startup-time open,
// local-file import, or background scheduler tick. The temporary
// FLIP_WEB_LOCAL_USER_ID adapter is isolated in web_local.go.
//
// Every setting that used to be a flag (--host, --port, --user, the
// plugin's file paths) is gone. What replaces it is
// tlweb.LoadSecurityConfig, read entirely from FLIP_WEB_* environment
// variables rather than flags: flags are visible in a process listing, and
// the acceptance criteria this command implements require secret values to
// never appear in command output. LoadSecurityConfig fails closed --
// before this command opens anything or binds a port -- on any missing or
// malformed setting, and does so identically whether FLIP_WEB_ADDR names a
// loopback address or a public one. The explicitly insecure localhost
// compatibility adapter branches before this production configuration path.
func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "Start the flip web server",
		Long: "Start the flip web server.\n\n" +
			"Serves the public and Browser authentication surface (tax config, CSRF, " +
			"login, identity, logout, session listing and revocation) plus the signed-in " +
			"Account's own offer ledger: its offers, its last buy prices, and its " +
			"flip-classification overrides, protected page shells, and administrator-only Swagger. Every other route is denied until its own " +
			"owning feature lands. Personal routes serve the authenticated caller's " +
			"Account only, so this command takes no --user. Configured entirely through " +
			"FLIP_WEB_* environment variables -- see docs/architecture.md. " +
			"Reads and writes the shared journal.db at its default location. " +
			"Temporary local RuneLite compatibility can be enabled by setting " +
			"FLIP_WEB_LOCAL_USER_ID to an existing Account id; this bypasses authentication " +
			"and serves plain HTTP on numeric loopback only.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWeb(cmd)
		},
	}
}

func runWeb(cmd *cobra.Command) error {
	if userID := localWebUserID(); userID != "" {
		return runInsecureLocalWeb(cmd, userID)
	}

	secCfg, err := tlweb.LoadSecurityConfig(os.Getenv)
	if err != nil {
		return err
	}

	srv := tlweb.NewServer(tlweb.Config{
		GitSHA:      gitSHA(),
		Security:    secCfg,
		JournalPath: journal.DefaultJournalPath,
	})
	defer srv.Close()

	httpServer := &http.Server{
		Addr:      secCfg.Addr,
		Handler:   srv.SecureHandler(),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(cmd.OutOrStdout(), "Serving on %s\n", secCfg.Addr)
	err = httpServer.ListenAndServeTLS(secCfg.TLSCertFile, secCfg.TLSKeyFile)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
