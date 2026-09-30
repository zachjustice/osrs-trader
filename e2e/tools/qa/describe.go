package main

// describe.go is what the operator actually reads. It is separate from
// session.go because it is a product surface of its own: a manual QA pass is
// only as good as the instructions in front of it, and two of the notes here
// exist because the person running it would otherwise be misled -- the
// self-signed certificate warning, and the same-browser-profile limit issue
// #90 left behind.

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// describe prints everything a QA operator needs and nothing they must not
// see: the deployment keys and the SMTP password stay in the process.
func (s *session) describe(w io.Writer) {
	fmt.Fprintf(w, "\nflip QA environment\n\n")
	writeAligned(w, "  ", [][2]string{
		{"server", s.BaseURL},
		{"certificate", s.CertFile},
		{"workdir", s.Dir},
		{"journal", s.JournalPath},
		{"binary", s.FlipBin},
		{"page shells", s.WebDist},
		{"mail capture", s.Mail.Addr()},
	})

	fmt.Fprintf(w, "\nWalk through\n\n")
	fmt.Fprintf(w, "  1. Register at %s\n", s.BaseURL+"/register")
	fmt.Fprintf(w, "     The verification link appears below, exactly as it was delivered.\n\n")
	fmt.Fprintf(w, "  2. Open the Plugin's authorization URL in the same browser:\n\n")
	fmt.Fprintf(w, "     %s\n\n", s.Plugin.EntryURL(s.BaseURL))
	fmt.Fprintf(w, "     It lands on %s carrying only the server's\n", s.BaseURL+"/authorize")
	fmt.Fprintf(w, "     opaque handle. A verified Account previews the request there; a\n")
	fmt.Fprintf(w, "     signed-out or unverified one is sent to sign in or verify first.\n\n")
	writeAligned(w, "     ", [][2]string{
		{"code_verifier", s.Plugin.Verifier},
		{"state", s.Plugin.State},
		{"callback", s.Plugin.RedirectURI},
	})
	fmt.Fprintf(w, "\n     Approving sends the browser to that callback, where nothing is\n")
	fmt.Fprintf(w, "     listening: the page fails to load and the code sits in the URL bar.\n")
	fmt.Fprintf(w, "  3. Copy the code from that URL, after checking it echoes the state\n")
	fmt.Fprintf(w, "     above, and finish the exchange by hand:\n\n")
	fmt.Fprintf(w, "     curl --cacert %s \\\n", s.CertFile)
	fmt.Fprintf(w, "       -d grant_type=authorization_code -d client_id=%s \\\n", pluginClientID)
	fmt.Fprintf(w, "       --data-urlencode code=<code from the URL> \\\n")
	fmt.Fprintf(w, "       --data-urlencode redirect_uri=%s \\\n", s.Plugin.RedirectURI)
	fmt.Fprintf(w, "       --data-urlencode code_verifier=%s \\\n", s.Plugin.Verifier)
	fmt.Fprintf(w, "       %s\n\n", s.BaseURL+"/api/auth/token")
	fmt.Fprintf(w, "     The 12-hour credential it returns authenticates a Plugin request:\n")
	fmt.Fprintf(w, "     curl --cacert %s -H 'Authorization: Bearer <token>' %s\n", s.CertFile, s.BaseURL+"/api/me")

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
	if s.removeDir {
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
