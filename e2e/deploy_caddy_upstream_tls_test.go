package e2e

import (
	"crypto/tls"
	"encoding/binary"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestCaddyVerifiesFlipWebOverHybridTLS runs the shipped Caddyfile, under the
// pinned Caddy release, in front of the compiled server and watches the
// loopback hop between them. Key agreement on that hop is hybrid
// (X25519MLKEM768) because both ends offer Go's default groups; the hop's
// authentication is still the classical private CA, which Caddy must keep
// enforcing (docs/deployment.md, The loopback certificate).
//
// A relay in front of flip web reads the ServerHello flip web sends, so the
// group recorded is the one the upstream itself selected.
func TestCaddyVerifiesFlipWebOverHybridTLS(t *testing.T) {
	t.Parallel()
	caddyBin := os.Getenv("FLIP_CADDY_BIN")
	if caddyBin == "" {
		t.Skip("FLIP_CADDY_BIN is unset; run `deploy/validate-caddy.sh --bin` and export its path")
	}

	w := harness.NewWorkdir(t)
	certFile, keyFile, caFile := writeUpstreamCertificate(t)
	web := w.StartWeb(t, map[string]string{
		"FLIP_WEB_ORIGIN":          "https://" + caddyHost,
		"FLIP_WEB_TLS_CERT_FILE":   certFile,
		"FLIP_WEB_TLS_KEY_FILE":    keyFile,
		"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1",
	})
	upstream := strings.TrimPrefix(web.BaseURL, "https://")

	t.Run("negotiates a hybrid group with the verified upstream", func(t *testing.T) {
		relay := startServerHelloRelay(t, upstream)
		px := startCaddy(t, caddyBin, relay.addr, caFile)
		resp := px.get(t, "https", caddyHost, "/api/tax-config", nil)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/tax-config through Caddy = %d: %s", resp.StatusCode, body)
		}
		hellos := relay.hellos()
		if len(hellos) == 0 {
			t.Fatal("flip web sent no ServerHello through the relay")
		}
		for _, hello := range hellos {
			if hello.version != tls.VersionTLS13 || hello.group != tls.X25519MLKEM768 {
				t.Errorf("flip web negotiated %s with %v, want TLS 1.3 with %v",
					tls.VersionName(hello.version), hello.group, tls.X25519MLKEM768)
			}
		}
	})

	// Each case reaches flip web's handshake, so the 502 is Caddy refusing
	// the certificate rather than failing to connect. Caddy retries a failed
	// upstream handshake like a refused dial, for lb_try_duration, so these
	// cases shorten it to answer within the client's timeout.
	_, _, otherCA := writeUpstreamCertificate(t)
	shortRetry := map[string]string{"lb_try_duration 60s": "lb_try_duration 1s"}
	for _, tc := range []struct {
		name       string
		ca         string
		serverName string
		wantLog    string
	}{
		{"rejects an upstream from another CA", otherCA, "localhost", "x509: certificate signed by unknown authority"},
		{"rejects an upstream certificate for another name", caFile, "flip-upstream.invalid", "not flip-upstream.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := startServerHelloRelay(t, upstream)
			edits := map[string]string{"tls_server_name localhost": "tls_server_name " + tc.serverName}
			maps.Copy(edits, shortRetry)
			px, output := launchCaddy(t, caddyBin, relay.addr, tc.ca, edits)
			var status int
			for deadline := time.Now().Add(15 * time.Second); status != http.StatusBadGateway; time.Sleep(100 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("Caddy never answered 502 (last status %d):\n%s", status, output.String())
				}
				resp, err := px.do("https", caddyHost, "/api/tax-config", nil)
				if err != nil {
					continue
				}
				readAndClose(t, resp)
				status = resp.StatusCode
				if status == http.StatusOK {
					t.Fatalf("Caddy proxied to an upstream it should not trust:\n%s", output.String())
				}
			}
			if len(relay.hellos()) == 0 {
				t.Fatal("Caddy answered 502 without a TLS handshake reaching flip web")
			}
			if log := output.String(); !strings.Contains(log, tc.wantLog) {
				t.Errorf("Caddy's log lacks upstream verification error %q:\n%s", tc.wantLog, log)
			}
		})
	}
}

// serverHello is what a server's TLS ServerHello selected.
type serverHello struct {
	version uint16
	group   tls.CurveID
}

// serverHelloRelay forwards TCP connections to target unchanged, recording
// the ServerHello in the first record the target sends on each.
type serverHelloRelay struct {
	addr   string
	target string

	mu       sync.Mutex
	observed []serverHello
	conns    []net.Conn
}

func startServerHelloRelay(t *testing.T, target string) *serverHelloRelay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &serverHelloRelay{addr: listener.Addr().String(), target: target}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.serve(client)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, conn := range r.conns {
			conn.Close()
		}
	})
	return r
}

func (r *serverHelloRelay) hellos() []serverHello {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]serverHello(nil), r.observed...)
}

func (r *serverHelloRelay) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	defer server.Close()
	r.mu.Lock()
	r.conns = append(r.conns, client, server)
	r.mu.Unlock()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.(*net.TCPConn).CloseWrite()
	}()

	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		return
	}
	record := make([]byte, binary.BigEndian.Uint16(header[3:]))
	if _, err := io.ReadFull(server, record); err != nil {
		return
	}
	if hello, ok := parseServerHello(header[0], record); ok {
		r.mu.Lock()
		r.observed = append(r.observed, hello)
		r.mu.Unlock()
	}
	if _, err := client.Write(append(header, record...)); err != nil {
		return
	}
	_, _ = io.Copy(client, server)
}

// parseServerHello reads a ServerHello (RFC 8446 section 4.1.3) from a
// handshake record. The version is supported_versions' selection when
// present, and the group is key_share's, whose first two bytes name the group
// in both a ServerHello and a HelloRetryRequest.
func parseServerHello(recordType byte, record []byte) (serverHello, bool) {
	const handshakeRecord, serverHelloType = 22, 2
	const supportedVersions, keyShare = 43, 51
	b := record
	take := func(n int) []byte {
		if n > len(b) {
			b = nil
			return nil
		}
		out := b[:n]
		b = b[n:]
		return out
	}
	if recordType != handshakeRecord {
		return serverHello{}, false
	}
	if head := take(4); head == nil || head[0] != serverHelloType {
		return serverHello{}, false
	}
	legacy := take(2)
	take(32) // random
	if id := take(1); id != nil {
		take(int(id[0]))
	}
	take(2) // cipher suite
	take(1) // compression method
	extLen := take(2)
	if legacy == nil || extLen == nil {
		return serverHello{}, false
	}
	hello := serverHello{version: binary.BigEndian.Uint16(legacy)}
	b = take(int(binary.BigEndian.Uint16(extLen)))
	for len(b) >= 4 {
		head := take(4)
		data := take(int(binary.BigEndian.Uint16(head[2:])))
		if len(data) < 2 {
			continue
		}
		switch binary.BigEndian.Uint16(head) {
		case supportedVersions:
			hello.version = binary.BigEndian.Uint16(data)
		case keyShare:
			hello.group = tls.CurveID(binary.BigEndian.Uint16(data))
		}
	}
	return hello, true
}
