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
// give that policy a real credential to check, so this command now serves
// GET /api/tax-config, GET /api/auth/csrf, POST /api/auth/login, GET /api/me
// and POST /api/auth/logout. Every other route stays denied until its own
// owning slice lands (plans/userlogin/README.md). Login/me/logout are also
// the first routes that make this command open journal.db, lazily, on their
// first request -- see tlweb.NewServer's doc comment; there is still no
// startup-time open, local-file import, or background scheduler tick.
//
// Every setting that used to be a flag (--host, --port, --user, the
// plugin's file paths) is gone. What replaces it is
// tlweb.LoadSecurityConfig, read entirely from FLIP_WEB_* environment
// variables rather than flags: flags are visible in a process listing, and
// the acceptance criteria this command implements require secret values to
// never appear in command output. LoadSecurityConfig fails closed --
// before this command opens anything or binds a port -- on any missing or
// malformed setting, and does so identically whether FLIP_WEB_ADDR names a
// loopback address or a public one: there is no development mode that
// relaxes it.
func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "Start the flip web server",
		Long: "Start the flip web server.\n\n" +
			"Serves GET /api/tax-config, GET /api/auth/csrf, POST /api/auth/login, " +
			"GET /api/me and POST /api/auth/logout; every other route is denied " +
			"until its own owning feature lands. Configured entirely through " +
			"FLIP_WEB_* environment variables -- see docs/architecture.md. " +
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
