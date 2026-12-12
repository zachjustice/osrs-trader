package main

// describe.go is what the operator actually reads. It is separate from
// session.go because it is a product surface of its own: a manual QA pass is
// only as good as the instructions in front of it, and two of the notes here
// exist because the person running it would otherwise be misled -- the
// self-signed certificate warning, and the same-browser-profile limit of
// Browser preview.

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// environment is every fact about a running deployment that a caller needs,
// computed once. The human walkthrough (describe) and the machine-readable
// `ready` event (-json) both render from this one value, so the two output
// modes cannot drift: a field added here is available to both, and the JSON
// tags are the published contract for agents (see e2e/README.md).
//
// It deliberately holds nothing the human mode withholds: the deployment's
// cookie and CSRF keys and the SMTP password are not fields of it, so no
// renderer can print them by accident. The PKCE verifier and state ARE here,
// because they are this launcher's own client-side values and a caller needs
// them to finish the token exchange.
type environment struct {
	BaseURL       string `json:"base_url"`
	FakeStripeURL string `json:"fake_stripe_url,omitempty"`
	CertFile      string `json:"cert_file"`
	Dir           string `json:"dir"`
	JournalPath   string `json:"journal_path"`
	FlipBin       string `json:"flip_bin"`
	WebPID        int    `json:"web_pid"`
	ScorerPID     int    `json:"scorer_pid"`
	WebDist       string `json:"web_dist"`
	MailAddr      string `json:"mail_addr"`
	// DirRemovedOnExit is false under -keep and for a caller-named -dir.
	DirRemovedOnExit bool              `json:"dir_removed_on_exit"`
	Plugin           pluginEnvironment `json:"plugin"`
}

// pluginEnvironment is the loopback PKCE authorization request, as the
// Plugin would have built it.
type pluginEnvironment struct {
	AuthorizationURL string `json:"authorization_url"`
	ClientID         string `json:"client_id"`
	RedirectURI      string `json:"redirect_uri"`
	CodeVerifier     string `json:"code_verifier"`
	State            string `json:"state"`
	DeviceName       string `json:"device_name"`
}

// environment snapshots the session's operator-visible facts.
func (s *session) environment() environment {
	return environment{
		BaseURL:          s.BaseURL,
		FakeStripeURL:    s.FakeStripeURL,
		CertFile:         s.CertFile,
		Dir:              s.Dir,
		JournalPath:      s.JournalPath,
		FlipBin:          s.FlipBin,
		WebPID:           s.proc.PID(),
		ScorerPID:        s.scorer.PID(),
		WebDist:          s.WebDist,
		MailAddr:         s.Mail.Addr(),
		DirRemovedOnExit: s.removeDir,
		Plugin: pluginEnvironment{
			AuthorizationURL: s.Plugin.EntryURL(s.BaseURL),
			ClientID:         pluginClientID,
			RedirectURI:      s.Plugin.RedirectURI,
			CodeVerifier:     s.Plugin.Verifier,
			State:            s.Plugin.State,
			DeviceName:       s.Plugin.DeviceName,
		},
	}
}

// describe prints everything a QA operator needs and nothing they must not
// see: the deployment keys and the SMTP password stay in the process.
func (s *session) describe(w io.Writer) {
	s.environment().describe(w)
}

func (e environment) describe(w io.Writer) {
	fmt.Fprintf(w, "\nflip QA environment\n\n")
	writeAligned(w, "  ", [][2]string{
		{"server", e.BaseURL},
		{"fake Stripe", e.FakeStripeURL},
		{"certificate", e.CertFile},
		{"workdir", e.Dir},
		{"journal", e.JournalPath},
		{"binary", e.FlipBin},
		{"page shells", e.WebDist},
		{"mail capture", e.MailAddr},
	})

	fmt.Fprintf(w, "\nWalk through\n\n")
	fmt.Fprintf(w, "  1. Register at %s\n", e.BaseURL+"/register")
	fmt.Fprintf(w, "     The verification link appears below, exactly as it was delivered.\n\n")
	fmt.Fprintf(w, "  2. Open the Plugin's authorization URL in the same browser:\n\n")
	fmt.Fprintf(w, "     %s\n\n", e.Plugin.AuthorizationURL)
	fmt.Fprintf(w, "     It lands on %s carrying only the server's\n", e.BaseURL+"/authorize")
	fmt.Fprintf(w, "     opaque handle. A verified Account previews the request there; a\n")
	fmt.Fprintf(w, "     signed-out or unverified one is sent to sign in or verify first.\n\n")
	writeAligned(w, "     ", [][2]string{
		{"code_verifier", e.Plugin.CodeVerifier},
		{"state", e.Plugin.State},
		{"callback", e.Plugin.RedirectURI},
	})
	fmt.Fprintf(w, "\n     Approving sends the browser to that callback, where nothing is\n")
	fmt.Fprintf(w, "     listening: the page fails to load and the code sits in the URL bar.\n")
	fmt.Fprintf(w, "  3. Copy the code from that URL, after checking it echoes the state\n")
	fmt.Fprintf(w, "     above, and finish the exchange by hand:\n\n")
	fmt.Fprintf(w, "     curl --cacert %s \\\n", e.CertFile)
	fmt.Fprintf(w, "       -d grant_type=authorization_code -d client_id=%s \\\n", e.Plugin.ClientID)
	fmt.Fprintf(w, "       --data-urlencode code=<code from the URL> \\\n")
	fmt.Fprintf(w, "       --data-urlencode redirect_uri=%s \\\n", e.Plugin.RedirectURI)
	fmt.Fprintf(w, "       --data-urlencode code_verifier=%s \\\n", e.Plugin.CodeVerifier)
	fmt.Fprintf(w, "       %s\n\n", e.BaseURL+"/api/auth/token")
	fmt.Fprintf(w, "     The one-hour credential it returns authenticates a Plugin request:\n")
	fmt.Fprintf(w, "     curl --cacert %s -H 'Authorization: Bearer <token>' %s\n", e.CertFile, e.BaseURL+"/api/me")

	fmt.Fprintf(w, "\nKnow before you start\n\n")
	fmt.Fprintf(w, "  * The verification return context lives in the SAME browser profile that\n")
	fmt.Fprintf(w, "    started the registration. Opening the emailed link in another profile --\n")
	fmt.Fprintf(w, "    or a private window -- loses it, and the page cannot send you back where\n")
	fmt.Fprintf(w, "    you came from. The pending authorization itself survives: the original\n")
	fmt.Fprintf(w, "    tab can still carry on.\n")
	fmt.Fprintf(w, "  * The certificate above is self-signed, so the browser will warn about it.\n")
	fmt.Fprintf(w, "    Click through, or trust that file to stop being asked.\n")
	fmt.Fprintf(w, "  * Mail is captured, never relayed: no message leaves this machine, and\n")
	fmt.Fprintf(w, "    every address you register here is fictional.\n")
	if e.DirRemovedOnExit {
		fmt.Fprintf(w, "  * The workdir above, journal and all, is removed when this exits.\n")
	} else {
		fmt.Fprintf(w, "  * The workdir above is kept when this exits; remove it yourself.\n")
	}

	fmt.Fprintf(w, "\nCaptured mail and server output follow. Press Ctrl-C to stop.\n")
}

// writeAligned prints label/value rows in two aligned columns under indent,
// without the trailing whitespace tabwriter would otherwise leave on a row
// whose value is short.
func writeAligned(w io.Writer, indent string, rows [][2]string) {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		fmt.Fprintf(tw, "%s%s\t%s\n", indent, row[0], row[1])
	}
	tw.Flush()
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}
