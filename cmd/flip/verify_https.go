package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/httpsverify"
)

// verify-https is the operator's check after a public certificate rollout
// (docs/deployment.md, Verifying the public certificate). It prints what the
// endpoint served before the verdict, so a failure shows what to fix.

func newVerifyHTTPSCmd() *cobra.Command {
	var host, connect, caFile string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "verify-https",
		Short: "Check that a public HTTPS endpoint serves a trusted P-384 leaf over hybrid TLS 1.3",
		Long: "Makes one TLS 1.3 handshake with --host (or --connect) and sends no request. Fails unless the " +
			"chain is trusted for --host, the leaf key is ECDSA P-384, and key exchange negotiated " +
			httpsverify.RequiredGroup.String() + ". See docs/deployment.md.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVar(&host, "host", "", "hostname the certificate must cover, such as flip.zachjustice.dev (required)")
	cmd.Flags().StringVar(&connect, "connect", "", "host:port to dial instead of --host:443")
	cmd.Flags().StringVar(&caFile, "ca-file", "", "PEM file of trusted roots (default: the system's)")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "give up on the handshake after this long")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if host == "" {
			return errors.New("--host is required: the public hostname to verify")
		}
		opts := httpsverify.Options{Host: host, Addr: connect}
		if caFile != "" {
			pemBytes, err := os.ReadFile(caFile)
			if err != nil {
				return err
			}
			opts.Roots = x509.NewCertPool()
			if !opts.Roots.AppendCertsFromPEM(pemBytes) {
				return fmt.Errorf("--ca-file %s holds no PEM certificate", caFile)
			}
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		report, err := httpsverify.Verify(ctx, opts)
		printHTTPSReport(cmd.OutOrStdout(), report)
		if err != nil {
			return fmt.Errorf("verify-https failed:\n%w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "OK: %s serves a trusted %s leaf over %s with %s\n",
			report.Host, report.LeafAlgorithm, tls.VersionName(report.Version), report.Group)
		return nil
	}
	return cmd
}

func printHTTPSReport(out io.Writer, r httpsverify.Report) {
	line := func(label, value string) { fmt.Fprintf(out, "%-9s %s\n", label, value) }
	line("host", r.Host)
	line("address", r.Addr)
	if r.Version == 0 {
		return
	}
	line("protocol", tls.VersionName(r.Version))
	line("group", r.Group.String())
	line("leaf", r.LeafAlgorithm)
	line("subject", r.Subject)
	line("issuer", r.Issuer)
	line("expires", r.NotAfter.UTC().Format(time.RFC3339))
	if r.Trusted {
		line("chain", "trusted for "+r.Host)
	} else {
		line("chain", "NOT trusted for "+r.Host)
	}
}
