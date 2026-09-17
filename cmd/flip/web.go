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

	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// newWebCmd starts the public-only web server issue #28 (T1: Secure server
// entry points and deny unclassified routes) replaces the old blanket
// startup refusal with. See internal/tradelog/web's package doc comment and
// policy.go for what actually answers a request now: everything except
// GET /api/tax-config and GET /api/auth/csrf is denied, because this build
// still has no browser session, bearer-token, or administrator check --
// those are later steps (plans/userlogin/README.md). Nothing here reads
// the local Offer History File, opens a journal, or starts the live
// scheduler: no route this command exposes needs one (see NewServer's doc
// comment).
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
		Short: "Start the flip web server's public-only surface",
		Long: "Start the flip web server.\n\n" +
			"Serves only GET /api/tax-config and GET /api/auth/csrf; every other " +
			"route is denied until a later feature adds browser authentication. " +
			"Configured entirely through FLIP_WEB_* environment variables -- see " +
			"docs/architecture.md.",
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
		GitSHA:   gitSHA(),
		Security: secCfg,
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
