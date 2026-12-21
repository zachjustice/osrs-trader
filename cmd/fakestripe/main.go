// Command fakestripe serves the hermetic Stripe API and hosted Checkout used by
// production-path browser tests. It is test tooling, never part of flip web.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "loopback listener")
	webhook := flag.String("webhook", "", "compiled flip web webhook URL")
	cert := flag.String("cert", "", "QA deployment certificate")
	shortPeriod := flag.Int64("short-period-seconds", 0, "short paid period for exact-boundary QA")
	flag.Parse()
	pem, err := os.ReadFile(*cert)
	if err != nil {
		log.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		log.Fatal("invalid QA certificate")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", WebhookURL: *webhook, WebhookClient: client, PublicURL: "http://" + listener.Addr().String(), ShortPeriodSeconds: *shortPeriod})
	handler := fake.Handler()
	fmt.Printf("fake Stripe listening on %s\n", listener.Addr())
	log.Fatal(http.Serve(listener, handler))
}
