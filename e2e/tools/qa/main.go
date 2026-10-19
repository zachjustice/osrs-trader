// Command qa launches one isolated, disposable `flip web` deployment for
// manual QA of the Account lifecycle: the compiled HTTPS server, a throwaway
// journal, and the e2e suite's own SMTP capture server, all torn down on exit.
// It prints a ready-to-open Plugin authorization URL and every message the
// server delivers, link included.
//
//	cd e2e
//	go run ./tools/qa
//	go run ./tools/qa -addr 127.0.0.1:9443 -keep
//	go run ./tools/qa -json    # newline-delimited events for an agent
//
// It is a development tool, not part of the product: nothing it does is
// reachable from `flip` itself. Its own tests DO run in CI, since they are
// part of the e2e module's `go test ./...` -- which is why it honors FLIP_BIN
// rather than rebuilding over the binary that workflow just built.
//
// What it is NOT is a weaker server mode. It configures the ordinary
// production path (real TLS, a complete validated FLIP_WEB_*/FLIP_MAIL_*
// environment) and would fail closed alongside a real deployment. See e2e/README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	opts := options{}
	var jsonMode bool
	// The CLI's default address is fixed rather than ephemeral so a browser's
	// certificate exception and the operator's own bookmarks survive a
	// restart. A second concurrent launcher needs -addr.
	flag.StringVar(&opts.Addr, "addr", "127.0.0.1:8443", "loopback host:port to serve HTTPS on; the host must be a numeric address, and port 0 picks a free one")
	flag.StringVar(&opts.Dir, "dir", "", "empty directory for the disposable journal and certificates; one that already holds a journal is refused (default: a fresh temp directory, removed on exit)")
	flag.StringVar(&opts.FlipBin, "bin", "", "prebuilt flip binary (default: $FLIP_BIN, else build <root>/bin/flip)")
	flag.StringVar(&opts.RepoRoot, "root", "", "repository root (default: walk up from the working directory)")
	flag.BoolVar(&opts.BuildWeb, "build-web", false, "rebuild web/dist even when it is already present")
	flag.StringVar(&opts.FakeStripeBin, "stripe-bin", "", "hermetic fake Stripe binary for a billing QA journey")
	flag.StringVar(&opts.ClockFile, "clock-file", "", "absolute path to a mutable Unix-seconds clock file for a billing boundary journey")
	flag.BoolVar(&opts.KeepDir, "keep", false, "keep the workdir after exit, to inspect the journal")
	flag.BoolVar(&jsonMode, "json", false, "write newline-delimited JSON events (ready, mail, stopping) to stdout instead of the walkthrough; progress and server output go to stderr")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "qa: unexpected argument %q\n", flag.Arg(0))
		flag.Usage()
		os.Exit(2)
	}

	// Progress about building and starting is prose, so in JSON mode it goes
	// to stderr and stdout carries nothing but events.
	var out reporter = humanReporter{os.Stdout}
	opts.Log = os.Stdout
	if jsonMode {
		out = &jsonReporter{out: os.Stdout, diagnostics: os.Stderr}
		opts.Log = os.Stderr
	}
	if err := run(opts, out); err != nil {
		fmt.Fprintf(os.Stderr, "qa: %v\n", err)
		os.Exit(1)
	}
}

func run(opts options, out reporter) error {
	// Signal handling is installed BEFORE anything is created, so a Ctrl-C
	// during a slow build or start still leaves nothing behind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, opts, out)
}

// serve starts a session, reports it ready, and follows it until ctx ends.
// A start failure returns before anything is reported, so no `ready` line is
// ever emitted for a deployment that did not come up.
func serve(ctx context.Context, opts options, out reporter) error {
	session, err := startSession(opts)
	if err != nil {
		return err
	}
	defer session.close()
	return serveSession(ctx, session, out)
}

// serveSession is serve for a session that is already up.
func serveSession(ctx context.Context, session *session, out reporter) error {
	if err := out.ready(session.environment()); err != nil {
		return err
	}
	// follow returns nil only when ctx ended it, so anything else is a real
	// failure -- the server process going away on its own, above all.
	if err := session.follow(ctx, out); err != nil {
		return err
	}
	return out.stopping()
}
