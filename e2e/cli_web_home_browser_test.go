package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type qaReadyEvent struct {
	Event   string `json:"event"`
	BaseURL string `json:"base_url"`
}

func TestHomeBrowserJourneyUsesQAHTTPSDeployment(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	flipBin := os.Getenv("FLIP_BIN")
	if !filepath.IsAbs(flipBin) {
		t.Fatal("FLIP_BIN must be an absolute path to the compiled flip binary")
	}
	playwright := filepath.Join(root, "web", "node_modules", ".bin", "playwright")
	if _, err := os.Stat(playwright); err != nil {
		t.Fatalf("production Home browser check needs web dependencies: %v", err)
	}

	qaBin := filepath.Join(t.TempDir(), "qa")
	build := exec.Command("go", "build", "-o", qaBin, "./tools/qa")
	build.Dir = filepath.Join(root, "e2e")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build e2e/tools/qa: %v\n%s", err, output)
	}

	qa := exec.Command(
		qaBin,
		"-json",
		"-addr", "127.0.0.1:0",
		"-root", root,
		"-bin", flipBin,
	)
	var diagnostics bytes.Buffer
	qa.Stderr = &diagnostics
	stdout, err := qa.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := qa.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- qa.Wait() }()
	defer func() {
		if qa.Process != nil {
			_ = qa.Process.Signal(os.Interrupt)
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = qa.Process.Kill()
			<-done
		}
	}()

	ready := make(chan string, 1)
	readErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			var event qaReadyEvent
			if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
				readErr <- fmt.Errorf("decode QA event: %w", err)
				return
			}
			if event.Event == "ready" {
				ready <- event.BaseURL
				return
			}
		}
		readErr <- scanner.Err()
	}()

	var baseURL string
	select {
	case baseURL = <-ready:
	case err := <-readErr:
		if err == nil {
			err = fmt.Errorf("QA exited before reporting ready")
		}
		t.Fatalf("start e2e/tools/qa: %v\n%s", err, diagnostics.String())
	case err := <-done:
		t.Fatalf("e2e/tools/qa exited before reporting ready: %v\n%s", err, diagnostics.String())
	case <-time.After(45 * time.Second):
		t.Fatalf("e2e/tools/qa did not report ready\n%s", diagnostics.String())
	}

	browser := exec.Command(playwright, "test", "--config", "playwright.production.config.ts")
	browser.Dir = filepath.Join(root, "web")
	browser.Env = withEnv(os.Environ(), "FLIP_QA_BASE_URL", baseURL)
	if output, err := browser.CombinedOutput(); err != nil {
		t.Fatalf("production Home browser journey: %v\n%s\nQA diagnostics:\n%s", err, output, diagnostics.String())
	}
}

func withEnv(env []string, name, value string) []string {
	prefix := name + "="
	without := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			without = append(without, entry)
		}
	}
	return append(without, prefix+value)
}
