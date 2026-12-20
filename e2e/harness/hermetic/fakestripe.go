package hermetic

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// StartFakeStripe starts the compiled fake Stripe API on a port it binds
// itself. Its readiness announcement identifies the listener this child owns;
// there is no gap between choosing the port and binding it. Log receives both
// streams as they arrive and must support concurrent writes.
func StartFakeStripe(bin string, log io.Writer, args ...string) (*WebProcess, string, error) {
	argv := append([]string{bin, "-addr", "127.0.0.1:0"}, args...)
	output := &LockedBuffer{}
	client := &http.Client{
		Timeout:   QAProbeTimeout,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	var origin string
	proc, err := StartWeb(WebOptions{
		Argv: argv,
		Tee:  io.MultiWriter(output, log),
		Ready: func() error {
			if origin == "" {
				_, rest, found := strings.Cut(output.String(), "fake Stripe listening on ")
				addr, _, complete := strings.Cut(rest, "\n")
				if !found || !complete {
					return errors.New("waiting for fake Stripe to announce its listener")
				}
				host, port, err := net.SplitHostPort(addr)
				number, portErr := strconv.Atoi(port)
				if err != nil || portErr != nil || host != "127.0.0.1" || number <= 0 || number > 65535 {
					return fmt.Errorf("invalid fake Stripe listener %q", addr)
				}
				origin = "http://" + addr
			}
			resp, err := client.Get(origin + "/_fake/state")
			if err != nil {
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("fake Stripe state: HTTP %d", resp.StatusCode)
			}
			return nil
		},
	})
	if err != nil {
		return nil, "", fmt.Errorf("start fake Stripe: %w", err)
	}
	return proc, origin, nil
}
