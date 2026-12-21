package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/artifactstore"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/errorreport"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
	tlweb "github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/web"
)

// tls-readiness is the provider half of the post-quantum readiness check
// (docs/deployment.md, Provider TLS readiness). It reads the same
// environment flip web and journal backup run with, so each probe offers
// what that connection's client offers; the probe itself sends no request and
// no credential (internal/tlsprobe).

// readinessCheck is one row of the inventory: a target to probe, or why
// there is none.
type readinessCheck struct {
	name   string
	target tlsprobe.Target
	// skip, when set, replaces the probe: "not configured", or a reason the
	// connection has no TLS.
	skip string
	// configErr is a configuration the service itself would refuse.
	configErr error
}

func newTLSReadinessCmd() *cobra.Command {
	var requireHybrid bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "tls-readiness",
		Short: "Report the TLS key exchange flip negotiates with Stripe, SMTP, backup storage and the error relay",
		Long: "Reads FLIP_STRIPE_*, FLIP_MAIL_*, FLIP_BACKUP_S3_* and FLIP_ERROR_REPORTING_* (with FLIP_WEB_ORIGIN) " +
			"as flip web and journal backup do, and makes one TLS handshake with each configured provider using that " +
			"client's TLS settings; SMTP uses the transport's mandatory STARTTLS. No request, AUTH or credential is sent. " +
			"Fails when a handshake or certificate check fails, and with --require-hybrid when a provider negotiates a " +
			"classical group. See docs/deployment.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().BoolVar(&requireHybrid, "require-hybrid", false, "also fail when a provider negotiates a classical (non-hybrid) group")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "give up on each handshake after this long")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		return runTLSReadiness(cmd.Context(), cmd.OutOrStdout(), readinessChecks(os.Getenv), timeout, requireHybrid)
	}
	return cmd
}

func readinessChecks(get func(string) string) []readinessCheck {
	var checks []readinessCheck

	stripe := readinessCheck{name: "stripe"}
	if cfg, configured, err := billing.LoadOptionalConfig(get, tlweb.IsLoopbackOrigin(get("FLIP_WEB_ORIGIN"))); err != nil {
		stripe.configErr = err
	} else if !configured {
		stripe.skip = "not configured"
	} else if target, tlsEnabled, err := billing.TLSProbeTarget(cfg, get("FLIP_STRIPE_API_BASE")); err != nil {
		stripe.configErr = err
	} else if !tlsEnabled {
		stripe.skip = "plain http loopback endpoint, no TLS"
	} else {
		stripe.target = target
	}
	checks = append(checks, stripe)

	smtp := readinessCheck{name: "smtp"}
	if cfg, configured, err := mail.LoadOptionalConfig(get); err != nil {
		smtp.configErr = err
	} else if !configured {
		smtp.skip = "not configured"
	} else {
		smtp.target = cfg.TLSProbeTarget()
	}
	checks = append(checks, smtp)

	backup := readinessCheck{name: "backup-storage", skip: "not configured"}
	for _, name := range artifactstore.Env {
		if strings.TrimSpace(get(name)) == "" {
			continue
		}
		backup.skip = ""
		if cfg, err := artifactstore.LoadConfig(get); err != nil {
			backup.configErr = err
		} else if target, ok := cfg.TLSProbeTarget(); ok {
			backup.target = target
		} else {
			backup.skip = "plain http loopback endpoint, no TLS"
		}
		break
	}
	checks = append(checks, backup)

	relay := readinessCheck{name: "error-relay"}
	if cfg, configured, err := errorreport.LoadOptionalConfig(get); err != nil {
		relay.configErr = err
	} else if !configured {
		relay.skip = "not configured"
	} else {
		relay.target = cfg.TLSProbeTarget()
	}
	return append(checks, relay)
}

func runTLSReadiness(ctx context.Context, out io.Writer, checks []readinessCheck, timeout time.Duration, requireHybrid bool) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "CONNECTION\tADDRESS\tMODE\tPROTOCOL\tGROUP\tRESULT")
	var failures []string
	for _, check := range checks {
		switch {
		case check.configErr != nil:
			fmt.Fprintf(table, "%s\t-\t-\t-\t-\tFAIL configuration\n", check.name)
			failures = append(failures, fmt.Sprintf("%s: %v", check.name, check.configErr))
			continue
		case check.skip != "":
			fmt.Fprintf(table, "%s\t-\t-\t-\t-\t%s\n", check.name, check.skip)
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, timeout)
		report, err := tlsprobe.Probe(probeCtx, check.target)
		cancel()
		protocol, group := "-", "-"
		if report.Version != 0 {
			protocol, group = tls.VersionName(report.Version), report.Group.String()
		}
		result := "classical"
		switch {
		case errors.Is(err, tlsprobe.ErrNegotiation):
			result = "FAIL negotiation"
		case errors.Is(err, tlsprobe.ErrUntrusted):
			result = "FAIL trust"
		case err != nil:
			result = "FAIL"
		case report.Hybrid():
			result = "hybrid"
		case requireHybrid:
			result = "FAIL classical"
			err = fmt.Errorf("negotiated %s; --require-hybrid wants a hybrid group", report.Group)
		}
		if err == nil && report.Trusted {
			result += ", trusted"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", check.name, check.target.Addr, check.target.Mode, protocol, group, result)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", check.name, err))
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(failures) > 0 {
		return fmt.Errorf("tls-readiness failed:\n%s", strings.Join(failures, "\n"))
	}
	return nil
}
