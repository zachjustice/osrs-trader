package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// Server is a running `flip web` subprocess, started against a real port
// (not net/http/httptest -- @app.on_event("startup") only fires under a real
// ASGI server; a bare fastapi.testclient.TestClient does not run it, which
// is exactly the startup-import gap this suite exists to cover).
type Server struct {
	BaseURL string
	cmd     *exec.Cmd
	client  *http.Client
}

// freePort asks the OS for an unused TCP port by binding :0 and closing
// immediately -- `flip web` itself has no way to bind :0 and report back
// which port it chose, so the harness must pick one up front.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// StartServer launches `flip web` (via FLIP_BIN) as a subprocess with cwd =
// the workdir, waits for /api/tax-config to answer (up to ~20s), and
// registers a cleanup that kills and waits on the process. extraArgs are
// appended after the standard --port (e.g. "--journal-path", "--plugin-file").
func (w *Workdir) StartServer(t *testing.T, apiBase string, now float64, extraArgs ...string) *Server {
	t.Helper()
	port := freePort(t)

	bin := flipBin()
	if len(bin) == 0 {
		t.Fatalf("FLIP_BIN resolved to an empty command")
	}
	args := append(append([]string{}, bin[1:]...), "web", "--port", strconv.Itoa(port))
	args = append(args, extraArgs...)

	cmd := exec.Command(bin[0], args...)
	cmd.Dir = w.Dir
	cmd.Env = w.Env(apiBase, now)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start flip web: %v", err)
	}

	srv := &Server{
		BaseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		cmd:     cmd,
		client:  &http.Client{Timeout: 5 * time.Second},
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	})

	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		status, _, err := srv.GetJSON("/api/tax-config")
		if err == nil && status == http.StatusOK {
			return srv
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("flip web did not become ready within 20s: %v\nstdout:\n%s\nstderr:\n%s",
		lastErr, stdout.String(), stderr.String())
	return nil
}

// GetJSON issues GET path against the server and returns the status code
// and raw response body.
func (s *Server) GetJSON(path string) (int, []byte, error) {
	resp, err := s.client.Get(s.BaseURL + path)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// PostJSON POSTs the given value (marshaled to JSON) to path and returns
// the status code and raw response body.
func (s *Server) PostJSON(path string, payload any) (int, []byte, error) {
	return s.doWithBody(http.MethodPost, path, payload)
}

// PutJSON PUTs the given value (marshaled to JSON) to path and returns the
// status code and raw response body.
func (s *Server) PutJSON(path string, payload any) (int, []byte, error) {
	return s.doWithBody(http.MethodPut, path, payload)
}

func (s *Server) doWithBody(method, path string, payload any) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.BaseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, respBody, nil
}

// PostRaw POSTs raw bytes with the given content-type -- for malformed-JSON
// cases the typed PostJSON can't express.
func (s *Server) PostRaw(path, contentType string, raw []byte) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, s.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
